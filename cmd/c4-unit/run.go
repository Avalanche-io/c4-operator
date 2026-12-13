package main

// c4-unit run, the tool runner (schema/README.md; DESIGN.md 10.6, Tools).
// Every unit that runs a tool starts it. It reads the tool's tool.yaml from
// $C4_TOOLS and the resolved parameters from $C4_PARAMS, fills in the
// command's format strings, and starts the command. It reads every line the
// tool prints for the progress protocol (openjd_*, c4_*) and the tool's
// patterns, writes .c4/progress, .c4/status and preview/<frame>.png, masks
// redacted values in the log, ends the tool after a stall, and on exit
// writes .c4/outcome and exits with the tool's code.
//
// What the lowering gives it: C4_TOOLS (the tool's tree), C4_PARAMS (a
// JSON object, defaults filled and PATHs absolute), C4_OUTPUT (the job's
// tree), the unit's frames (C4_FRAME_START, C4_FRAME_END and C4_FRAME_STEP,
// else C4_FRAMES), C4_JOB, C4_SHOT, C4_UNIT, C4_UNIT_NAME, and the
// submitter's roots for a path map (C4_SOURCE_ROOTS, [{os, path}]). On a
// host runner C4_RUNNER is host.
//
// What the tool gets besides: C4_TREE, a C4_PARAM_<NAME> per parameter, and
// C4_PATH_MAP when there is a map. Its exit status is the runner's, except
// 124 after a stall and 2 when it could not be started. A run that stops at
// a safe point (exit 10 after c4-unit safepoint or wait) leaves no outcome.

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/Avalanche-io/c4-operator/internal/needs"
	"github.com/Avalanche-io/c4-operator/schema"
)

const (
	// stallCode is the runner's exit status after it ended a stalled tool,
	// as timeout(1)'s.
	stallCode = 124
	// setupCode is its exit status when the tool could not be started.
	setupCode = 2
	// stopGrace is how long a tool has between SIGTERM and SIGKILL.
	stopGrace = 10 * time.Second
	masked    = "********"
)

// outcome is .c4/outcome: succeeded, or failed with a class and a reason.
// c4 farm's local runner reads it for its error message. On a farm
// nothing reads it: the node relaying it and the queue acting on it are
// not built.
type outcome struct {
	Result   string `json:"result"`
	Class    string `json:"class,omitempty"`
	Reason   string `json:"reason,omitempty"`
	ExitCode int    `json:"exitCode"`
	Stalled  bool   `json:"stalled,omitempty"`
}

// failClasses are the classes of a failure, strongest first: a permanent
// error means neither an answer nor a retry can help; a question means the
// brief lacks a fact, which a seat or a retry cannot supply; a missing seat
// explains the errors that follow it.
var failClasses = []string{"permanent", "question", "licence", "retry"}

// stronger reports whether class a outranks class b ("" ranks last).
func stronger(a, b string) bool {
	if a == "" || b == "" {
		return a != ""
	}
	return slices.Index(failClasses, a) < slices.Index(failClasses, b)
}

// testReadPause, set only by tests, pauses before each line of the tool's
// is read, as a loaded machine does.
var testReadPause time.Duration

// frames is the unit's chunk: start to end by step.
type frames struct {
	start, end, step int
	known            bool
	// list is an irregular chunk's frames (1001,1004,1010-1012), sorted;
	// label is the chunk as the farm wrote it.
	list  []int
	label string
}

func (f frames) count() int {
	switch {
	case !f.known:
		return 0
	case f.list != nil:
		return len(f.list)
	}
	return (f.end-f.start)/f.step + 1
}

func (f frames) has(n int) bool {
	if f.list != nil {
		_, ok := slices.BinarySearch(f.list, n)
		return ok
	}
	return f.known && n >= f.start && n <= f.end && (n-f.start)%f.step == 0
}

func (f frames) String() string {
	switch {
	case !f.known:
		return ""
	case f.list != nil:
		return f.label
	case f.start == f.end:
		return strconv.Itoa(f.start)
	case f.step > 1:
		return fmt.Sprintf("%d-%d:%d", f.start, f.end, f.step)
	}
	return fmt.Sprintf("%d-%d", f.start, f.end)
}

// unitFrames reads the chunk from C4_FRAME_START, C4_FRAME_END and
// C4_FRAME_STEP, else from the label in C4_FRAMES. A chunk that is not one
// range (C4_FRAMES 1001,1004,1010-1012) is read as its list of frames.
func unitFrames(e env) (frames, error) {
	if label := e.get("C4_FRAMES"); strings.Contains(label, ",") {
		return frameList(label)
	}
	s, en := e.get("C4_FRAME_START"), e.get("C4_FRAME_END")
	if s == "" {
		label := e.get("C4_FRAMES")
		if label == "" {
			return frames{}, nil
		}
		s, en, _ = strings.Cut(label, "-")
	}
	if en == "" {
		en = s
	}
	f := frames{step: 1, known: true}
	var err1, err2, err3 error
	f.start, err1 = strconv.Atoi(s)
	f.end, err2 = strconv.Atoi(en)
	if st := e.get("C4_FRAME_STEP"); st != "" {
		f.step, err3 = strconv.Atoi(st)
	}
	if err := errors.Join(err1, err2, err3); err != nil || f.step < 1 || f.end < f.start {
		return frames{}, fmt.Errorf("the unit's frames %s-%s (step %q) are not a range", s, en, e.get("C4_FRAME_STEP"))
	}
	return f, nil
}

// runner is one run of a tool.
type runner struct {
	e      env
	tree   string
	tool   *schema.Tool
	params map[string]any
	frames frames
	start  time.Time

	progress []progressRule
	errs     map[string][]*regexp.Regexp
	ignore   []*regexp.Regexp
	previews *regexp.Regexp // over paths relative to the tree; group 1 is the frame
	previewQ chan previewJob

	mu        sync.Mutex
	masks     []string
	last      time.Time    // the tool's last line
	written   float64      // the progress last written
	lines     int          // lines read
	pathRules []pathRule   // the path map's rules
	done      map[int]bool // frames finished
	previewed map[int]bool // frames whose preview is queued
	class     string       // from c4_fail
	reason    string       // from c4_fail
	failText  string       // from openjd_fail
	patClass  string       // from the tool's error patterns
	patLine   string
	// asked is set when the question that stands is the one c4-unit
	// needs wrote to the termination log in this run
	asked bool
}

type progressRule struct {
	re           *regexp.Regexp
	percent, frm int
}

type previewJob struct {
	src   string
	frame int
}

// runTool is `c4-unit run`.
func runTool(e env, stdout, stderr io.Writer) (int, error) {
	tree, err := output(e, "")
	if err != nil {
		return setupCode, err
	}
	r := &runner{e: e, tree: tree, start: e.clock(), done: map[int]bool{}, previewed: map[int]bool{}}
	if e.get("C4_RECHECK") == "1" && toolKind(e) != "agent" {
		// Only a tool that reasons (kind agent) can tell whether its
		// question still applies, so for any other a re-check runs
		// nothing: the question stands as it was, for a person, the lead
		// or the job's answerer.
		text := strings.TrimSpace(e.get("C4_NEEDED"))
		var about []string
		if a := strings.TrimSpace(e.get("C4_NEEDED_ABOUT")); a != "" {
			about = strings.Split(a, ", ")
		}
		msg := needs.Message(text, e.get("C4_NEEDED_WHY"), about)
		if err := os.WriteFile(terminationLog(e), []byte(msg), 0o644); err != nil {
			return 1, err
		}
		r.writeOutcome(outcome{Result: "failed", Class: "question", Reason: text, ExitCode: needsCode})
		fmt.Fprintln(stderr, "c4-unit: a re-check: this tool does not re-check its own question; it stands")
		return needsCode, nil
	}
	cmd, err := r.prepare()
	if err != nil {
		r.writeOutcome(outcome{Result: "failed", Class: "permanent", Reason: err.Error(), ExitCode: setupCode})
		return setupCode, err
	}
	return r.run(cmd, stdout, stderr)
}

// prepare reads the tool and its parameters and builds the command.
func (r *runner) prepare() (*exec.Cmd, error) {
	dir := r.e.get("C4_TOOLS")
	if dir == "" {
		return nil, errors.New("C4_TOOLS is not set: the runner needs the tool's tree")
	}
	b, err := os.ReadFile(filepath.Join(dir, "tool.yaml"))
	if err != nil {
		return nil, err
	}
	t, errs := schema.ParseTool(b)
	if len(errs) > 0 {
		return nil, fmt.Errorf("tool.yaml: %s", toolErrors(errs))
	}
	r.tool = t
	r.params = map[string]any{}
	if p := r.e.get("C4_PARAMS"); p != "" {
		d := json.NewDecoder(strings.NewReader(p))
		d.UseNumber()
		if err := d.Decode(&r.params); err != nil {
			return nil, fmt.Errorf("C4_PARAMS is not a JSON object: %w", err)
		}
	}
	if err := r.resolveParams(); err != nil {
		return nil, err
	}
	if r.frames, err = unitFrames(r.e); err != nil {
		return nil, err
	}
	if err := r.compile(); err != nil {
		return nil, err
	}

	// The path map comes first: {{Run.PathMap}} names it.
	pathMap, err := r.writePathMap()
	if err != nil {
		return nil, err
	}
	vals := r.values(dir, pathMap)
	var argv []string
	for i, a := range r.tool.Runs.Command {
		v, ok, err := expand(a, vals)
		if err != nil {
			return nil, fmt.Errorf("runs.command[%d]: %w", i, err)
		}
		if ok {
			argv = append(argv, v)
		} else if i == 0 {
			argv = append(argv, "")
		}
	}
	if len(argv) == 0 || argv[0] == "" {
		if r.e.get("C4_RUNNER") == "host" {
			return nil, fmt.Errorf("runs.command is empty once filled in: runs.host.exe has no entry for %s", hostOS())
		}
		return nil, errors.New("runs.command is empty once filled in (is runs.exe set?)")
	}
	cmd := exec.Command(argv[0], argv[1:]...)
	cmd.Env = r.childEnv(pathMap)
	keys := make([]string, 0, len(r.tool.Runs.Env))
	for k := range r.tool.Runs.Env {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	for _, k := range keys {
		if strings.HasPrefix(k, "C4_") {
			return nil, fmt.Errorf("runs.env.%s: the farm's C4_ variables cannot be set", k)
		}
		v, ok, err := expand(r.tool.Runs.Env[k], vals)
		if err != nil {
			return nil, fmt.Errorf("runs.env.%s: %w", k, err)
		}
		if ok {
			cmd.Env = append(cmd.Env, k+"="+v)
		}
	}
	// the program is found on the tool's own PATH, which runs.env may set
	if found, ok := lookPath(argv[0], envValue(cmd.Env, "PATH")); ok {
		cmd.Path, cmd.Err = found, nil
	}
	if w := r.tool.Runs.Workdir; w != "" {
		v, ok, err := expand(w, vals)
		if err != nil || !ok {
			return nil, fmt.Errorf("runs.workdir %q: %v", w, orElse(err, "empty once filled in"))
		}
		if !filepath.IsAbs(v) {
			v = filepath.Join(r.tree, v)
		}
		cmd.Dir = v
	}
	return cmd, nil
}

func orElse(err error, otherwise string) string {
	if err != nil {
		return err.Error()
	}
	return otherwise
}

// compile reads the tool's patterns.
func (r *runner) compile() error {
	for i, p := range r.tool.Progress {
		re, err := regexp.Compile(p.Match)
		if err != nil {
			return fmt.Errorf("progress[%d].match: %w", i, err)
		}
		g := max(p.Percent, p.Frame)
		if g < 1 || g > re.NumSubexp() {
			return fmt.Errorf("progress[%d]: group %d is not in %q", i, g, p.Match)
		}
		r.progress = append(r.progress, progressRule{re: re, percent: p.Percent, frm: p.Frame})
	}
	lists := map[string][]string{
		"licence": r.tool.Errors.Licence, "permanent": r.tool.Errors.Permanent,
		"question": r.tool.Errors.Question, "retry": r.tool.Errors.Retry, "ignore": r.tool.Errors.Ignore,
	}
	r.errs = map[string][]*regexp.Regexp{}
	for class, pats := range lists {
		for i, p := range pats {
			re, err := regexp.Compile(p)
			if err != nil {
				return fmt.Errorf("errors.%s[%d]: %w", class, i, err)
			}
			if class == "ignore" {
				r.ignore = append(r.ignore, re)
			} else {
				r.errs[class] = append(r.errs[class], re)
			}
		}
	}
	if r.tool.Previews != "" {
		re, err := framePattern(r.tool.Previews)
		if err != nil {
			return fmt.Errorf("previews: %w", err)
		}
		r.previews = re
	}
	return nil
}

// framePattern turns a previews pattern (render/**/*.$F4.exr) into a
// regular expression over slash paths relative to the tree, its first
// group the frame number. A frame token is $F, $F4, <F>, <F4>, %d or %04d.
func framePattern(p string) (*regexp.Regexp, error) {
	var b strings.Builder
	b.WriteString("^")
	frame := false
	for i := 0; i < len(p); {
		rest := p[i:]
		if n := frameToken(rest); n > 0 {
			if frame {
				return nil, fmt.Errorf("%q has two frame tokens", p)
			}
			frame = true
			b.WriteString(`(-?[0-9]+)`)
			i += n
			continue
		}
		switch {
		case strings.HasPrefix(rest, "**/"):
			b.WriteString(`(?:[^/]+/)*`)
			i += 3
		case strings.HasPrefix(rest, "**"):
			b.WriteString(`.*`)
			i += 2
		case rest[0] == '*':
			b.WriteString(`[^/]*`)
			i++
		case rest[0] == '?':
			b.WriteString(`[^/]`)
			i++
		default:
			b.WriteString(regexp.QuoteMeta(rest[:1]))
			i++
		}
	}
	if !frame {
		return nil, fmt.Errorf("%q has no frame token ($F4, <F4> or %%04d)", p)
	}
	b.WriteString("$")
	return regexp.Compile(b.String())
}

var frameTokenRE = regexp.MustCompile(`^(?:\$F[0-9]?|<F[0-9]?>|%0?[0-9]?d)`)

func frameToken(s string) int {
	return len(frameTokenRE.FindString(s))
}

// values are the format strings' values. A name that is known but has no
// value (an optional parameter left out, a job with no shot) is absent.
func (r *runner) values(toolDir, pathMap string) func(string) (string, bool, error) {
	declared := map[string]bool{}
	for _, p := range r.tool.Params {
		declared[p.Name] = true
	}
	f := r.frames
	n := func(i int) string { return strconv.Itoa(i) }
	return func(name string) (string, bool, error) {
		if p, ok := strings.CutPrefix(name, "Param."); ok {
			v, has := r.params[p]
			if !has && !declared[p] {
				return "", false, fmt.Errorf("{{%s}}: the tool has no parameter %q", name, p)
			}
			s, ok := scalar(v)
			return s, ok && s != "", nil
		}
		var v string
		switch name {
		case "Unit.Frames":
			v = f.String()
		case "Unit.FrameStart":
			v = ifKnown(f.known, n(f.start))
		case "Unit.FrameEnd":
			v = ifKnown(f.known, n(f.end))
		case "Unit.FrameCount":
			v = ifKnown(f.known, n(f.count()))
		case "Unit.Name":
			v = r.e.get("C4_UNIT_NAME")
			if v == "" {
				v = r.e.get("C4_UNIT_LABEL")
			}
		case "Unit.Index":
			v = r.e.get("C4_UNIT")
		case "Job.Tree":
			v = r.tree
		case "Job.Shot":
			v = r.e.get("C4_SHOT")
		case "Job.Name":
			v = r.e.get("C4_JOB")
		case "Tool.Dir":
			v = toolDir
		case "Run.Exe":
			v = r.exe()
		case "Run.PathMap":
			v = pathMap
		case "Run.PathMap.houdini":
			v = houdiniPathMap(r.pathRules)
		default:
			return "", false, fmt.Errorf("{{%s}} is not a format string the runner knows", name)
		}
		return v, v != "", nil
	}
}

func ifKnown(known bool, s string) string {
	if known {
		return s
	}
	return ""
}

// exe is {{Run.Exe}}: runs.exe in a container, runs.host.exe for the
// host's operating system on a host runner.
func (r *runner) exe() string {
	if r.e.get("C4_RUNNER") != "host" {
		return r.tool.Runs.Exe
	}
	if r.tool.Runs.Host == nil {
		return ""
	}
	return r.tool.Runs.Host.Exe[hostOS()]
}

var formatRE = regexp.MustCompile(`\{\{\s*([A-Za-z_][A-Za-z0-9_.]*)\s*\}\}`)

// expand fills in a string's format strings. ok is false when a value it
// names is absent, which removes the argument (or the variable).
func expand(s string, val func(string) (string, bool, error)) (string, bool, error) {
	ok := true
	var err error
	out := formatRE.ReplaceAllStringFunc(s, func(m string) string {
		v, has, e := val(formatRE.FindStringSubmatch(m)[1])
		if e != nil && err == nil {
			err = e
		}
		ok = ok && has
		return v
	})
	if err == nil && strings.Contains(out, "{{") {
		err = fmt.Errorf("%q has a malformed format string", s)
	}
	return out, ok, err
}

// scalar is a parameter's value as one string: numbers as written, booleans
// as true or false, lists and objects as JSON. A missing or null value is
// absent.
func scalar(v any) (string, bool) {
	switch v := v.(type) {
	case nil:
		return "", false
	case string:
		return v, true
	case json.Number:
		return v.String(), true
	case bool:
		return strconv.FormatBool(v), true
	}
	b, _ := json.Marshal(v)
	return string(b), true
}

// envName is a parameter's variable (schema.ParamEnv): C4_PARAM_ and its
// name in upper snake case (frameRange is C4_PARAM_FRAME_RANGE).
func envName(p string) string { return schema.ParamEnv(p) }

// childEnv is the tool's environment: the unit's, plus C4_TREE, a
// variable per parameter, and the path map.
func (r *runner) childEnv(pathMap string) []string {
	environ := os.Environ
	if r.e.environ != nil {
		environ = r.e.environ
	}
	out := slices.DeleteFunc(environ(), func(kv string) bool { return strings.HasPrefix(kv, "C4_PARAM_") })
	out = append(out, "C4_TREE="+r.tree)
	names := make([]string, 0, len(r.params))
	for k := range r.params {
		names = append(names, k)
	}
	slices.Sort(names)
	for _, k := range names {
		if s, ok := scalar(r.params[k]); ok {
			out = append(out, envName(k)+"="+s)
		}
	}
	if pathMap != "" {
		out = append(out, "C4_PATH_MAP="+pathMap)
	}
	return out
}

// pathRule is one rule of the path map: a root the submitter's paths start
// with, and where it is here.
type pathRule struct {
	Windows  bool
	From, To string
}

// houdiniPathMap is the path map as HOUDINI_PATHMAP takes it, JSON text
// from each root to where it is here ({"S:/shows": "/show"}); Houdini
// writes Windows paths with forward slashes. "" with no rules.
func houdiniPathMap(rules []pathRule) string {
	if len(rules) == 0 {
		return ""
	}
	m := map[string]string{}
	for _, x := range rules {
		from := x.From
		if x.Windows {
			from = strings.ReplaceAll(from, `\`, "/")
		}
		m[from] = x.To
	}
	b, _ := json.Marshal(m)
	return string(b)
}

// writePathMap writes OpenJD's pathmapping-1.0 rules from each root the
// submitter recorded ($C4_SOURCE_ROOTS) to the tree, and returns its path,
// or "" with no roots.
func (r *runner) writePathMap() (string, error) {
	src := r.e.get("C4_SOURCE_ROOTS")
	if src == "" {
		return "", nil
	}
	var roots []struct{ OS, Path string }
	if err := json.Unmarshal([]byte(src), &roots); err != nil {
		return "", fmt.Errorf("C4_SOURCE_ROOTS: %w", err)
	}
	type rule struct {
		SourcePathFormat string `json:"source_path_format"`
		SourcePath       string `json:"source_path"`
		DestinationPath  string `json:"destination_path"`
	}
	doc := struct {
		Version string `json:"version"`
		Rules   []rule `json:"path_mapping_rules"`
	}{Version: "pathmapping-1.0", Rules: []rule{}}
	for _, root := range roots {
		format := "POSIX"
		switch strings.ToLower(root.OS) {
		case "windows":
			format = "WINDOWS"
		case "linux", "macos", "darwin", "posix":
		default:
			return "", fmt.Errorf("C4_SOURCE_ROOTS: os %q is not windows, linux or macos", root.OS)
		}
		if root.Path == "" || root.Path == r.tree && format == "POSIX" {
			continue
		}
		doc.Rules = append(doc.Rules, rule{format, root.Path, r.tree})
	}
	if len(doc.Rules) == 0 {
		return "", nil
	}
	for _, x := range doc.Rules {
		r.pathRules = append(r.pathRules, pathRule{Windows: x.SourcePathFormat == "WINDOWS", From: x.SourcePath, To: x.DestinationPath})
	}
	b, _ := json.MarshalIndent(doc, "", "  ")
	p := filepath.Join(r.tree, ".c4", "path-map.json")
	return p, writeAtomic(p, append(b, '\n'))
}

// run starts the tool and reads it until it exits.
func (r *runner) run(cmd *exec.Cmd, stdout, stderr io.Writer) (int, error) {
	// One pipe for both of the tool's streams, so the runner reads its
	// lines in the order it wrote them: a secret it announces on stdout is
	// masked on stderr from then on, however late the announcement is read.
	// Two pipes would lose that order. A pipe of our own, not cmd's: Wait
	// would close cmd's at the tool's exit, and a child it left behind
	// holding the pipe would hang its own.
	outR, outW, err := os.Pipe()
	if err != nil {
		return setupCode, err
	}
	cmd.Stdout, cmd.Stderr = outW, outW
	ownGroup(cmd)
	r.last = r.e.clock()
	err = cmd.Start()
	outW.Close()
	if err != nil {
		outR.Close()
		r.writeOutcome(outcome{Result: "failed", Class: "permanent", Reason: "could not start the tool: " + err.Error(), ExitCode: setupCode})
		return setupCode, err
	}

	r.previewQ = make(chan previewJob, 1024)
	var previewsDone sync.WaitGroup
	previewsDone.Add(1)
	go func() { defer previewsDone.Done(); r.makePreviews() }()

	readDone := make(chan struct{})
	go func() { defer close(readDone); r.read(outR, stdout) }()

	exited := make(chan struct{})
	waitErr := make(chan error, 1)
	go func() {
		waitErr <- cmd.Wait()
		close(exited)
	}()

	sigs := r.e.signals
	if sigs == nil {
		ch := make(chan os.Signal, 2)
		signal.Notify(ch, syscall.SIGTERM, syscall.SIGINT)
		defer signal.Stop(ch)
		sigs = ch
	}
	var watching sync.WaitGroup
	stopWatch := make(chan struct{})
	if r.previews != nil {
		watching.Add(1)
		go func() { defer watching.Done(); r.watchTree(stopWatch) }()
	}

	var stalled bool
	var signalled os.Signal
	tick := time.NewTicker(r.tickEvery())
	defer tick.Stop()
	proc := cmd.Process
wait:
	for {
		select {
		case <-exited:
			break wait
		case s := <-sigs:
			signalled = s
			signalGroup(proc, s)
		case <-tick.C:
			if stalled || r.tool.Stall == nil || r.tool.Stall.QuietMinutes < 1 {
				continue
			}
			if r.quiet() < time.Duration(r.tool.Stall.QuietMinutes)*r.e.minute() {
				continue
			}
			stalled = true
			fmt.Fprintf(stderr, "c4-unit: no output for %d minutes: ending the tool\n", r.tool.Stall.QuietMinutes)
			signalGroup(proc, syscall.SIGTERM)
			go func() {
				select {
				case <-exited:
				case <-time.After(r.e.grace()):
					signalGroup(proc, syscall.SIGKILL)
				}
			}()
		}
	}
	// The last lines, however far behind the reader is, unless something
	// the tool left behind keeps the pipe open: it is closed once a grace
	// passes with nothing read.
	for read := r.linesRead(); ; {
		select {
		case <-readDone:
		case <-time.After(r.e.grace()):
			if n := r.linesRead(); n != read {
				read = n
				continue
			}
			outR.Close()
			<-readDone
		}
		break
	}
	close(stopWatch)
	watching.Wait()
	if r.previews != nil {
		r.scanTree(nil, true)
	}
	close(r.previewQ)
	previewsDone.Wait()

	code := exitCode(cmd.ProcessState, <-waitErr)
	o := r.result(code, stalled, signalled)
	r.writeOutcome(o)
	switch {
	case o.Class == "question":
		// raised as c4-unit needs raises it: exit 12, the question as the
		// termination message, so the farm escalates it rather than
		// spending a retry
		if !r.asked {
			if err := os.WriteFile(terminationLog(r.e), []byte(o.Reason), 0o644); err != nil {
				return 1, err
			}
		}
		return needsCode, nil
	case code == needsCode && o.Result == "failed":
		// a stronger class than the question c4-unit needs raised: not
		// escalated as one, and the termination message says the failure,
		// not the question
		if err := os.WriteFile(terminationLog(r.e), []byte(o.Reason), 0o644); err != nil {
			return 1, err
		}
		return 1, nil
	}
	if o.Result == "succeeded" {
		r.setProgress(1)
	}
	if stalled {
		return stallCode, nil
	}
	return code, nil
}

// result is the run's outcome. A tool that stopped at a safe point (exit
// 10 after c4-unit safepoint or wait, in this run) has none: it neither
// finished nor failed, and runs again.
func (r *runner) result(code int, stalled bool, signalled os.Signal) outcome {
	if code == stopCode && !stalled && r.touched(filepath.Join(r.tree, ".c4", "safepoint")) {
		return outcome{}
	}
	if code == 0 && !stalled {
		return outcome{Result: "succeeded"}
	}
	needs, needed := "", false
	if code == needsCode {
		needs, needed = r.needs()
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	o := outcome{Result: "failed", ExitCode: code, Stalled: stalled}
	// the strongest class any source gave, and its reason
	type said struct{ class, reason string }
	best := said{}
	for _, s := range []said{{r.class, r.reason}, {r.patClass, r.patLine}} {
		if stronger(s.class, best.class) {
			best = s
		}
	}
	if needed && stronger("question", best.class) {
		best = said{"question", "the brief lacks information: " + needs}
		r.asked = true
	}
	switch {
	case best.class != "":
		// a class the tool reported stands, even when it then stalled
		o.Class, o.Reason = best.class, best.reason
		if o.Reason == "" && best.class == r.class {
			o.Reason = r.failText
		}
		if o.Reason == "" && best.class == r.class {
			o.Reason = r.patLine
		}
	case stalled:
		o.Class, o.Reason = "retry", fmt.Sprintf("no output for %d minutes", r.tool.Stall.QuietMinutes)
	case signalled == nil && r.tool.RetryOn != nil && len(r.tool.RetryOn.ExitCodes) > 0 && !slices.Contains(r.tool.RetryOn.ExitCodes, code):
		o.Class, o.Reason = "permanent", fmt.Sprintf("exit status %d, which retryOn does not list", code)
	default:
		o.Class = "retry"
	}
	if o.Reason == "" {
		o.Reason = r.failText
	}
	if o.Reason == "" {
		o.Reason = r.patLine
	}
	if o.Reason == "" && signalled != nil {
		o.Reason = "stopped by " + signalled.String()
	}
	if o.Reason == "" {
		o.Reason = "exit status " + strconv.Itoa(code)
	}
	o.Reason = r.maskLocked(o.Reason)
	return o
}

// linesRead is how many of the tool's lines have been read.
func (r *runner) linesRead() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.lines
}

// touched reports whether the file was written during this run.
func (r *runner) touched(p string) bool {
	info, err := os.Stat(p)
	return err == nil && !info.ModTime().Before(r.start.Add(-time.Second))
}

// needs is what `c4-unit needs` left in the termination log in this run.
func (r *runner) needs() (string, bool) {
	p := r.e.get("C4_TERMINATION_LOG")
	if p == "" {
		p = "/dev/termination-log"
	}
	if !r.touched(p) {
		return "", false
	}
	b, _ := os.ReadFile(p)
	s := strings.TrimSpace(string(b))
	return strings.ReplaceAll(s, "\n", "; "), s != ""
}

func (r *runner) writeOutcome(o outcome) {
	p := filepath.Join(r.tree, ".c4", "outcome")
	if o.Result == "" {
		os.Remove(p)
		return
	}
	b, _ := json.Marshal(o)
	if err := writeAtomic(p, append(b, '\n')); err != nil {
		fmt.Fprintln(r.e.errOut(), "c4-unit: outcome:", err)
	}
}

// read copies the tool's output (its stdout and stderr, in the order it
// wrote them) to the log, a line at a time, masked, and reads each line for
// the protocol and the tool's patterns.
func (r *runner) read(src io.Reader, dst io.Writer) {
	br := bufio.NewReaderSize(src, 64<<10)
	for {
		line, err := br.ReadString('\n')
		if line != "" {
			r.line(strings.TrimRight(line, "\r\n"), dst)
		}
		if err != nil {
			return
		}
	}
}

func (r *runner) line(l string, dst io.Writer) {
	if testReadPause > 0 {
		time.Sleep(testReadPause)
	}
	r.mu.Lock()
	r.last = r.e.clock()
	r.lines++
	if v, ok := cutProto(l, "openjd_redacted_env"); ok {
		if _, secret, ok := strings.Cut(v, "="); ok && secret != "" {
			r.masks = append(r.masks, secret)
		}
	}
	shown := r.maskLocked(l)
	r.mu.Unlock()
	io.WriteString(dst, shown+"\n")

	if r.protocol(shown) {
		return
	}
	for _, re := range r.ignore {
		if re.MatchString(l) {
			return
		}
	}
	r.patterns(l, shown)
}

func cutProto(l, key string) (string, bool) {
	v, ok := strings.CutPrefix(l, key+":")
	return strings.TrimSpace(v), ok
}

// protocol reads one protocol line, and reports whether it was one.
func (r *runner) protocol(l string) bool {
	if v, ok := cutProto(l, "openjd_progress"); ok {
		if f, err := strconv.ParseFloat(v, 64); err == nil {
			r.setProgress(f / 100)
		}
		return true
	}
	if v, ok := cutProto(l, "openjd_status"); ok {
		if err := writeAtomic(filepath.Join(r.tree, ".c4", "status"), []byte(v+"\n")); err != nil {
			fmt.Fprintln(r.e.errOut(), "c4-unit: status:", err)
		}
		return true
	}
	if v, ok := cutProto(l, "openjd_fail"); ok {
		// the failure's own words; a reason c4_fail gave stands over them
		r.mu.Lock()
		r.failText = v
		r.mu.Unlock()
		return true
	}
	if _, ok := cutProto(l, "openjd_redacted_env"); ok {
		return true
	}
	if v, ok := cutProto(l, "c4_frame"); ok {
		num, path, _ := strings.Cut(v, " ")
		n, err := strconv.Atoi(num)
		if err != nil {
			return true
		}
		r.frameDone(n, strings.TrimSpace(path))
		return true
	}
	if v, ok := cutProto(l, "c4_fail"); ok {
		class, reason, _ := strings.Cut(v, " ")
		r.mu.Lock()
		if !slices.Contains(failClasses, class) {
			class, reason = "retry", v
		}
		if r.class == "" || stronger(class, r.class) {
			r.class, r.reason = class, strings.TrimSpace(reason)
		}
		r.mu.Unlock()
		return true
	}
	return false
}

// patterns reads a line with the tool's progress and error patterns. The
// strongest class any line matched is the failure's, and the first line
// of it the reason. Strongest, not first: a tool that buffers stdout but
// not stderr writes its lines out of the order it meant them.
func (r *runner) patterns(raw, shown string) {
	for _, p := range r.progress {
		m := p.re.FindStringSubmatch(raw)
		if m == nil {
			continue
		}
		if p.percent > 0 {
			if f, err := strconv.ParseFloat(m[p.percent], 64); err == nil {
				r.setProgress(f / 100)
			}
		} else if n, err := strconv.Atoi(m[p.frm]); err == nil {
			r.frameDone(n, "")
		}
	}
	for rank, class := range failClasses {
		for _, re := range r.errs[class] {
			if !re.MatchString(raw) {
				continue
			}
			r.mu.Lock()
			if r.patClass == "" || rank < slices.Index(failClasses, r.patClass) {
				r.patClass, r.patLine = class, truncate(strings.TrimSpace(shown), 500)
			}
			r.mu.Unlock()
			return
		}
	}
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "…"
}

func (r *runner) maskLocked(s string) string {
	for _, m := range r.masks {
		s = strings.ReplaceAll(s, m, masked)
	}
	return s
}

// setProgress writes .c4/progress. Within a run it never goes back.
func (r *runner) setProgress(f float64) {
	f = min(max(f, 0), 1)
	r.mu.Lock()
	if f <= r.written {
		r.mu.Unlock()
		return
	}
	r.written = f
	r.mu.Unlock()
	s := strconv.FormatFloat(f, 'f', 4, 64)
	s = strings.TrimRight(strings.TrimRight(s, "0"), ".")
	if err := writeAtomic(filepath.Join(r.tree, ".c4", "progress"), []byte(s+"\n")); err != nil {
		fmt.Fprintln(r.e.errOut(), "c4-unit: progress:", err)
	}
}

// frameDone counts a finished frame toward progress and, with a path,
// queues its preview.
func (r *runner) frameDone(n int, path string) {
	r.mu.Lock()
	r.done[n] = true
	done := 0
	for f := range r.done {
		if !r.frames.known || r.frames.has(f) {
			done++
		}
	}
	r.mu.Unlock()
	if total := r.frames.count(); total > 0 {
		r.setProgress(float64(done) / float64(total))
	}
	if path != "" {
		r.queuePreview(n, path)
	}
}

// queuePreview queues a frame's preview, once per frame.
func (r *runner) queuePreview(n int, path string) {
	if !imageExts[strings.ToLower(filepath.Ext(path))] {
		return // a frame's text or data output: nothing to show
	}
	if !filepath.IsAbs(path) {
		path = filepath.Join(r.tree, path)
	}
	r.mu.Lock()
	had := r.previewed[n]
	r.previewed[n] = true
	r.mu.Unlock()
	if had {
		return
	}
	select {
	case r.previewQ <- previewJob{path, n}:
	default:
		fmt.Fprintf(r.e.errOut(), "c4-unit: no preview of frame %d: the queue is full\n", n)
	}
}

// makePreviews makes each queued frame into preview/<frame>.png. One
// frame's failure never ends the others' (once, every frame after the
// first was given up). A frame whose preview fails is tried once more
// after the run, if its file has changed since (the tool was still
// writing it); one that failed complete would only fail again. A failure
// is said once, when it is final. A missing oiiotool is not a frame's
// failure: it is said once, and no frame that needs it is tried again;
// PNG and JPEG frames, which do not, go on.
func (r *runner) makePreviews() {
	type failure struct {
		j    previewJob
		err  error
		size int64
		mod  time.Time
	}
	var failed []failure
	noTool := false
	for j := range r.previewQ {
		if noTool && needsOiiotool(j.src) {
			continue
		}
		err := r.makePreview(j)
		switch {
		case err == nil:
		case errors.Is(err, errNoOiiotool):
			fmt.Fprintf(r.e.errOut(), "c4-unit: no previews: %v (PNG and JPEG frames are made without it)\n", err)
			noTool = true
		default:
			f := failure{j: j, err: err, size: -1}
			if info, serr := os.Stat(j.src); serr == nil {
				f.size, f.mod = info.Size(), info.ModTime()
			}
			failed = append(failed, f)
		}
	}
	for _, f := range failed {
		if info, err := os.Stat(f.j.src); err == nil && (info.Size() != f.size || !info.ModTime().Equal(f.mod)) {
			if f.err = r.makePreview(f.j); f.err == nil {
				continue
			}
		}
		fmt.Fprintf(r.e.errOut(), "c4-unit: no preview of frame %d: %v\n", f.j.frame, f.err)
	}
}

func (r *runner) makePreview(j previewJob) error {
	return preview(r.e, j.src, filepath.Join(r.tree, "preview", strconv.Itoa(j.frame)+".png"), 960)
}

// watchTree finds frames the tool writes that match its previews pattern.
// With no progress rules, they are its progress.
func (r *runner) watchTree(stop <-chan struct{}) {
	seen := map[string]fileState{}
	r.scanTree(seen, false) // what the tree held before: not this run's
	for k := range seen {
		seen[k] = fileState{size: seen[k].size, mod: seen[k].mod, counted: true}
	}
	t := time.NewTicker(r.e.poll())
	defer t.Stop()
	for {
		select {
		case <-stop:
			return
		case <-t.C:
			r.scanTree(seen, false)
		}
	}
}

type fileState struct {
	size    int64
	mod     time.Time
	stable  int
	counted bool
}

// scanTree looks for frames under the previews pattern's fixed prefix. A
// frame counts once its size and time have held for one scan (or at the
// end, final), and once only, unless it is written again. An empty one
// never counts while the tool runs, however long it holds: a writer that
// opens before it writes (GNU cp) leaves the file empty until its bytes
// come, and an empty file is not a frame yet. Whether the tool is alive is
// another question: any file of the pattern that appears or changes is
// sign of work for the stall rule, an empty one included, as it is when a
// frame counts. seen nil is the final scan: anything written since the run
// began counts, as the tool left it.
func (r *runner) scanTree(seen map[string]fileState, final bool) {
	root := r.tree
	if pre := fixedPrefix(r.tool.Previews); pre != "" {
		root = filepath.Join(r.tree, pre)
	}
	filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		rel, _ := filepath.Rel(r.tree, p)
		rel = filepath.ToSlash(rel)
		if d.IsDir() {
			if rel == ".c4" || rel == "preview" {
				return filepath.SkipDir
			}
			return nil
		}
		m := r.previews.FindStringSubmatch(rel)
		if m == nil {
			return nil
		}
		n, err := strconv.Atoi(m[1])
		if err != nil || r.frames.known && !r.frames.has(n) {
			return nil
		}
		info, err := d.Info()
		if err != nil {
			return nil
		}
		if seen == nil {
			if final && !info.ModTime().Before(r.start.Add(-time.Second)) {
				r.countTreeFrame(n, p)
			}
			return nil
		}
		s, had := seen[rel]
		switch {
		case !had:
			seen[rel] = fileState{size: info.Size(), mod: info.ModTime()}
			r.alive()
		case s.size != info.Size() || !s.mod.Equal(info.ModTime()):
			seen[rel] = fileState{size: info.Size(), mod: info.ModTime()}
			r.alive()
		case info.Size() == 0:
			// not written yet: it counts once its bytes have come and held
		case !s.counted:
			s.counted = true
			seen[rel] = s
			r.countTreeFrame(n, p)
		}
		return nil
	})
}

// alive notes a sign of the tool's work, for the stall rule.
func (r *runner) alive() {
	r.mu.Lock()
	r.last = r.e.clock()
	r.mu.Unlock()
}

// countTreeFrame takes a frame found in the tree: its preview, and, when
// the tool has no progress rules, its progress.
func (r *runner) countTreeFrame(n int, path string) {
	r.alive()
	if len(r.progress) == 0 {
		r.frameDone(n, "")
	}
	r.queuePreview(n, path)
}

// fixedPrefix is the leading directories of a pattern that hold no
// wildcard or frame token (render/ in render/**/*.$F4.exr).
func fixedPrefix(p string) string {
	dirs := strings.Split(p, "/")
	var out []string
	for _, d := range dirs[:len(dirs)-1] {
		if strings.ContainsAny(d, "*?$<%") {
			break
		}
		out = append(out, d)
	}
	return filepath.FromSlash(strings.Join(out, "/"))
}

// quiet is how long since the tool last showed it was working: a line in
// its log, or a frame in the tree.
func (r *runner) quiet() time.Duration {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.e.clock().Sub(r.last)
}

func (r *runner) tickEvery() time.Duration {
	if r.tool.Stall == nil || r.tool.Stall.QuietMinutes < 1 {
		return time.Hour
	}
	return min(max(time.Duration(r.tool.Stall.QuietMinutes)*r.e.minute()/20, 10*time.Millisecond), 5*time.Second)
}

func (e env) clock() time.Time {
	if e.now != nil {
		return e.now()
	}
	return time.Now()
}

func (e env) minute() time.Duration {
	if e.minuteLen > 0 {
		return e.minuteLen
	}
	return time.Minute
}

func (e env) grace() time.Duration {
	if e.stopGrace > 0 {
		return e.stopGrace
	}
	return stopGrace
}

func (e env) poll() time.Duration {
	if e.pollEvery > 0 {
		return e.pollEvery
	}
	return 2 * time.Second
}

func (e env) errOut() io.Writer {
	if e.stderr != nil {
		return e.stderr
	}
	return os.Stderr
}

// toolErrors lists a tool.yaml's refusals, as the farm states them.
func toolErrors(errs []schema.Error) string {
	var out []string
	for _, e := range errs {
		out = append(out, e.Path+": "+e.Message)
	}
	return strings.Join(out, "; ")
}

// resolveParams gives each declared parameter missing from C4_PARAMS its
// default, refuses a required one with no value, and makes a PATH (or each
// of a LIST[PATH]) written relative to the job's tree absolute, as the
// farm's lowering does, so a tool runs the same under c4 farm tool test.
func (r *runner) resolveParams() error {
	for _, p := range r.tool.Params {
		v, has := r.params[p.Name]
		if !has || v == nil {
			if p.Default == nil {
				return fmt.Errorf("parameter %s is required and has no value", p.Name)
			}
			v = p.Default
		}
		if s, ok := v.(string); ok && s == "" && p.Required() {
			return fmt.Errorf("parameter %s is required and is empty", p.Name)
		}
		switch p.Type {
		case "PATH":
			if s, ok := v.(string); ok {
				v = r.inTree(s)
			}
		case "LIST[PATH]":
			if list, ok := v.([]any); ok {
				out := make([]any, len(list))
				for i, e := range list {
					if s, ok := e.(string); ok {
						e = r.inTree(s)
					}
					out[i] = e
				}
				v = out
			}
		}
		r.params[p.Name] = v
	}
	return nil
}

// inTree is a path relative to the job's tree made absolute; an absolute
// path, or none, is left alone.
func (r *runner) inTree(p string) string {
	if p == "" || filepath.IsAbs(p) || strings.HasPrefix(p, "/") {
		return p
	}
	return filepath.Join(r.tree, filepath.FromSlash(p))
}

// hostOS is the operating system as tool.yaml names it: linux, windows or
// macos.
func hostOS() string {
	if runtime.GOOS == "darwin" {
		return "macos"
	}
	return runtime.GOOS
}

// envValue is a variable's last value in env, as exec gives it the child.
func envValue(env []string, key string) string {
	v := ""
	for _, kv := range env {
		if k, val, ok := strings.Cut(kv, "="); ok && (k == key || runtime.GOOS == "windows" && strings.EqualFold(k, key)) {
			v = val
		}
	}
	return v
}

// lookPath finds a program named without a directory on the given PATH.
func lookPath(name, path string) (string, bool) {
	if name == "" || strings.ContainsAny(name, `/\`) || path == "" {
		return "", false
	}
	exts := []string{""}
	if runtime.GOOS == "windows" && filepath.Ext(name) == "" {
		exts = []string{".exe", ".com", ".bat", ".cmd"}
	}
	for _, dir := range filepath.SplitList(path) {
		if dir == "" {
			continue
		}
		for _, ext := range exts {
			p := filepath.Join(dir, name+ext)
			if info, err := os.Stat(p); err == nil && !info.IsDir() && (runtime.GOOS == "windows" || info.Mode()&0o111 != 0) {
				return p, true
			}
		}
	}
	return "", false
}

// frameList reads a range expression (1001,1004,1010-1012, 1-9:2) as its
// frames.
func frameList(label string) (frames, error) {
	seen := map[int]bool{}
	var list []int
	for _, part := range strings.Split(label, ",") {
		part = strings.TrimSpace(part)
		rng, stepText, stepped := strings.Cut(part, ":")
		a, b, ranged := strings.Cut(rng, "-")
		start, err1 := strconv.Atoi(a)
		end, err2 := start, error(nil)
		if ranged {
			end, err2 = strconv.Atoi(b)
		}
		step, err3 := 1, error(nil)
		if stepped {
			step, err3 = strconv.Atoi(stepText)
		}
		if err := errors.Join(err1, err2, err3); err != nil || step < 1 || end < start {
			return frames{}, fmt.Errorf("the unit's frames %q are not a range expression", label)
		}
		for n := start; n <= end; n += step {
			if !seen[n] {
				seen[n] = true
				list = append(list, n)
			}
		}
	}
	slices.Sort(list)
	if len(list) == 0 {
		return frames{}, fmt.Errorf("the unit's frames %q name none", label)
	}
	return frames{start: list[0], end: list[len(list)-1], step: 1, known: true, list: list, label: label}, nil
}

// imageExts are the files a preview can be made from.
var imageExts = map[string]bool{".png": true, ".jpg": true, ".jpeg": true, ".exr": true, ".tif": true, ".tiff": true, ".dpx": true, ".hdr": true, ".tga": true}

// toolKind is the kind of the tool in C4_TOOLS ("" when it cannot be read).
func toolKind(e env) string {
	b, err := os.ReadFile(filepath.Join(e.get("C4_TOOLS"), "tool.yaml"))
	if err != nil {
		return ""
	}
	t, errs := schema.ParseTool(b)
	if len(errs) > 0 || t == nil {
		return ""
	}
	return t.Kind
}
