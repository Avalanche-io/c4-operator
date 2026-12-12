package main

import (
	"bufio"
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/Avalanche-io/c4"

	"github.com/Avalanche-io/c4-operator/internal/gitimport"
	"github.com/Avalanche-io/c4-operator/internal/provenance"
	"github.com/Avalanche-io/c4-operator/internal/view"
)

// importService runs imports of one repository into one store, one at a
// time, recording each in the mapping file. The one-shot command, the
// post-receive hook and the webhook listener all go through it.
type importService struct {
	base  gitimport.Options // repository, store and limits; no Rev or Ref
	out   string            // mapping file, or ""
	name  string            // repository name a webhook may give
	fetch bool              // fetch from origin before importing (a mirror)
	quiet bool
	log   io.Writer
	// chainMax re-bases a branch's chain after this many sections.
	chainMax int
	// storeChain stores the whole chain at the end of each run (one-shot
	// imports). Push-driven runs store it only when it is sealed; until
	// then the chain is its stored per-commit changesets.
	storeChain bool
	// signer signs an import record per commit as the importer's own
	// workload identity; nil signs none.
	signer *provenance.Signer

	mu sync.Mutex
}

// chainPath is the local file of a ref's chain, next to the mapping.
func (s *importService) chainPath(ref string) string {
	return filepath.Join(s.out+".chains", gitimport.ChainFileName(ref))
}

// refResult is what one import of one ref did, as the listener returns it.
type refResult struct {
	Ref     string             `json:"ref,omitempty"`
	Head    string             `json:"head,omitempty"`
	View    string             `json:"view,omitempty"`
	Since   string             `json:"since,omitempty"`
	Deleted bool               `json:"deleted,omitempty"`
	Commits []gitimport.Commit `json:"commits"`
	Skipped int                `json:"skipped"`
	// Chain is the ref's chain: base, head view and sections, and
	// the stored chain object when this run stored one.
	ChainBase     string `json:"chainBase,omitempty"`
	ChainHead     string `json:"chainHead,omitempty"`
	ChainSections int    `json:"chainSections,omitempty"`
	ChainObject   string `json:"chainObject,omitempty"`
	// ChainMissingBefore is the last mapping line of the ref's chain
	// before which lines are missing from the mapping: the commits they
	// recorded are no longer published. As the mapping had it when this
	// import began.
	ChainMissingBefore int     `json:"chainMissingBefore,omitempty"`
	FetchMs            float64 `json:"fetchMs"`
	TotalMs            float64 `json:"totalMs"`

	summary *gitimport.Summary
}

// importRef imports rev (ref when empty) and labels the commits with ref.
// With sinceLast it starts after the newest commit the mapping records
// for ref, so a push costs only its new commits.
func (s *importService) importRef(ctx context.Context, ref, rev string, sinceLast bool) (*refResult, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	start := time.Now()
	res := &refResult{Ref: ref}
	if s.fetch {
		t := time.Now()
		if out, err := exec.CommandContext(ctx, "git", "-C", s.base.Repo, "fetch", "--quiet", "--prune", "origin").CombinedOutput(); err != nil {
			return nil, fmt.Errorf("git fetch: %w: %s", err, strings.TrimSpace(string(out)))
		}
		res.FetchMs = msSince(t)
	}
	if rev == "" {
		rev = ref
	}
	if rev == "" {
		rev = "HEAD"
	}
	head, err := gitimport.ResolveCommit(ctx, s.base.Repo, rev)
	if err != nil {
		return nil, err
	}
	res.Head = head

	opts := s.base
	opts.Rev, opts.Ref = head, ref
	// The writer is opened (and the file locked) before the mapping is
	// read, so a concurrent import's lines are seen.
	var mw *gitimport.MappingWriter
	var prior []gitimport.Commit
	if s.out != "" {
		if mw, err = gitimport.AppendMapping(s.out); err != nil {
			return nil, err
		}
		defer mw.Close()
		if prior, err = gitimport.ReadMapping(s.out); err != nil {
			return nil, err
		}
		opts.Known = gitimport.KnownViews(prior)
		opts.KnownFiles = gitimport.KnownFiles(prior)
		if last := gitimport.LastByRef(prior)[ref]; sinceLast && ref != "" && last != "" {
			opts.Since = last
			res.Since = last
		}
	}
	var chain *gitimport.ChainFile
	if mw != nil && ref != "" {
		if err := os.MkdirAll(s.out+".chains", 0o755); err != nil {
			return nil, err
		}
		// Opened as the mapping records it, never at the file's own word:
		// a file torn by a crash, or ahead of or behind the mapping, is
		// made again from the stored changesets first.
		var repaired string
		if chain, repaired, err = s.openChain(ctx, ref, prior, opts); err != nil {
			return nil, err
		}
		if repaired != "" {
			fmt.Fprintf(s.log, "chain file for %s made again from the mapping: %s\n", ref, repaired)
		}
		if rc, ok := gitimport.ChainRecorded(prior, ref); ok && rc.MissingBefore != 0 {
			res.ChainMissingBefore = rc.MissingBefore
			fmt.Fprintf(s.log, "lines of the chain of %s are missing from the mapping before line %d: the commits they recorded are not published\n", ref, rc.MissingBefore)
		}
	}
	var writeErr error
	commits := []gitimport.Commit{}
	opts.Progress = func(c gitimport.Commit) {
		if s.signer != nil && writeErr == nil {
			c.Record, writeErr = s.signImport(ctx, ref, c)
		}
		written := false
		if chain != nil && writeErr == nil {
			written, writeErr = s.chainAppend(ctx, chain, ref, &c, mw)
		}
		if mw != nil && writeErr == nil && !written {
			writeErr = mw.Write(c)
		}
		commits = append(commits, c)
		if !s.quiet {
			printCommitTo(s.log, c)
		}
	}
	sum, err := gitimport.Run(ctx, opts)
	if err != nil {
		return nil, err
	}
	if writeErr != nil {
		return nil, fmt.Errorf("mapping file: %w", writeErr)
	}
	res.summary = sum
	res.Commits = commits
	res.Skipped = sum.Skipped
	if chain != nil && s.storeChain && chain.Sections > 0 {
		id, err := s.sealChain(ctx, chain, ref, mw)
		if err != nil {
			return nil, err
		}
		res.ChainObject = id.String()
	}
	if chain != nil && !chain.Empty() {
		res.ChainBase, res.ChainHead, res.ChainSections = chain.Base.String(), chain.Head.String(), chain.Sections
	}

	// Publish where the ref points. A ref moved to a commit imported
	// earlier (a new branch, a fast-forward to a known commit) gets a
	// ref-only line.
	known := gitimport.KnownViews(prior)
	for _, c := range sum.Commits {
		known[c.Commit] = c.View
	}
	if v, ok := known[head]; ok {
		res.View = v.String()
	}
	moved := len(sum.Commits) == 0 || sum.Commits[len(sum.Commits)-1].Commit != head
	if mw != nil && ref != "" && moved && gitimport.LastByRef(prior)[ref] != head {
		if err := mw.Write(gitimport.Commit{Commit: head, Ref: ref, RefOnly: true, View: known[head]}); err != nil {
			return nil, fmt.Errorf("mapping file: %w", err)
		}
	}
	res.TotalMs = msSince(start)
	return res, nil
}

// openChain opens ref's chain file as the mapping records it. A recorded
// changeset the store does not hold is made again from the repository
// first: its commit is imported again, which comes to the same changeset
// or is an error, and the chain is opened again. Each lost changeset is
// made again once; one that is still not there afterwards, a wrong object
// under a changeset's C4 ID, and a commit that cannot be imported again to
// what the mapping records are errors. The last names what is left: the
// mapping cut back to before the line, so the ref's commits from there are
// imported as the repository now has them.
func (s *importService) openChain(ctx context.Context, ref string, prior []gitimport.Commit, opts gitimport.Options) (*gitimport.ChainFile, string, error) {
	var made c4.ID
	for {
		chain, repaired, err := gitimport.OpenRecordedChain(ctx, s.chainPath(ref), s.base.Records, prior, ref)
		var lost *gitimport.CannotRemake
		if err == nil || !errors.As(err, &lost) || lost.Wrong {
			return chain, repaired, err
		}
		what := fmt.Sprintf("the changeset %s of commit %s (mapping line %d)", lost.Changeset, lost.Commit, lost.Line)
		if lost.Changeset == made {
			return nil, "", fmt.Errorf("%s was made again from the repository and still cannot be read from the store: %w", what, lost.Err)
		}
		if err := gitimport.Remake(ctx, opts, prior[lost.Line-1]); err != nil {
			return nil, "", fmt.Errorf("%s is not in the store and could not be made again from the repository: %w. What is left is to %s", what, err, cutLeft(prior, lost, err))
		}
		made = lost.Changeset
		fmt.Fprintf(s.log, "%s was not in the store and was made again from the repository\n", what)
	}
}

// cutLeft is the cut the mapping needs when a lost changeset cannot be
// made again from the repository. Cut back to before the changeset's line,
// the next import goes on from the view of the ref's line before it, which
// is the changeset's parent's. When the records of that view are lost too
// and could not be put back, that would fail in turn. Every line left that
// names the parent keeps it known by that view (an import under another
// ref, an import in full, a line that moved a ref to it), and every line
// left whose view is that view is a place an import can go on from: a
// commit that changed nothing the view records (an empty commit, a
// submodule bump) has its parent's view. So the cut is to before the first
// line that names the parent or has its view, and the next import goes on
// from a view further back and imports again what came after it.
func cutLeft(prior []gitimport.Commit, lost *gitimport.CannotRemake, err error) string {
	var pn *gitimport.ParentNotRemade
	if !errors.As(err, &pn) {
		return lost.CutBack()
	}
	gone := prior[lost.Line-1].ParentView
	for i := 0; i < lost.Line-1; i++ {
		if prior[i].Commit == pn.Parent || prior[i].View == gone {
			return (&gitimport.CannotRemake{Line: i + 1}).CutBack()
		}
	}
	return lost.CutBack()
}

// chainAppend appends a commit's changeset to its ref's chain and records
// the commit's place in it. A commit whose parent is not the chain's head
// (a force push, or a branch's first commit after it was moved) seals the
// chain and starts a new one from the parent. A chain that reaches
// chainMax sections is sealed and re-based on its head; then the commit's
// line is written here, before the seal line, and written reports true.
func (s *importService) chainAppend(ctx context.Context, chain *gitimport.ChainFile, ref string, c *gitimport.Commit, mw *gitimport.MappingWriter) (written bool, err error) {
	if c.Changeset.IsNil() {
		c.ChainBase, c.ChainSeq = chain.Base, chain.Sections
		return false, nil
	}
	if !chain.Empty() && chain.Head != c.ParentView {
		if chain.Sections > 0 {
			if _, err := s.sealChain(ctx, chain, ref, mw); err != nil {
				return false, err
			}
		}
		if err := chain.Rebase(c.ParentView); err != nil {
			return false, err
		}
	}
	if err := chain.Append(c.Patch, c.ParentView, c.View); err != nil {
		return false, fmt.Errorf("chain %s: %w", ref, err)
	}
	c.ChainBase, c.ChainSeq = chain.Base, chain.Sections
	if s.chainMax <= 0 || chain.Sections < s.chainMax {
		return false, nil
	}
	if err := mw.Write(*c); err != nil {
		return true, err
	}
	if _, err := s.sealChain(ctx, chain, ref, mw); err != nil {
		return true, err
	}
	return true, chain.Rebase(chain.Head)
}

// sealChain stores the whole chain and records it in the mapping.
func (s *importService) sealChain(ctx context.Context, chain *gitimport.ChainFile, ref string, mw *gitimport.MappingWriter) (c4.ID, error) {
	id, _, err := chain.Store(ctx, s.base.Sink)
	if err != nil {
		return c4.ID{}, fmt.Errorf("store chain %s: %w", ref, err)
	}
	line := gitimport.Commit{ChainRef: ref, View: chain.Head, ChainBase: chain.Base, Chain: id, ChainSections: chain.Sections}
	return id, mw.Write(line)
}

// refNamed returns the ref a request for a chain means, as the mapping
// spells it: the ref of that exact name when the mapping has it, and
// otherwise the one whose chain file has the name the request's would
// (a chain file's name does not tell a slash from an underscore, and
// requests were always matched by file name); the first in order when
// several do, so the answer does not change from one request to the next.
func refNamed(m []gitimport.Commit, ref string) string {
	refs := gitimport.LastByRef(m)
	if _, ok := refs[ref]; ok {
		return ref
	}
	var same []string
	for name := range refs {
		if gitimport.ChainFileName(name) == gitimport.ChainFileName(ref) {
			same = append(same, name)
		}
	}
	if len(same) == 0 {
		return ref
	}
	sort.Strings(same)
	return same[0]
}

// deleteRef records that ref no longer exists.
func (s *importService) deleteRef(ref string) (*refResult, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	res := &refResult{Ref: ref, Deleted: true, Commits: []gitimport.Commit{}}
	if s.out == "" {
		return res, nil
	}
	mw, err := gitimport.AppendMapping(s.out)
	if err != nil {
		return nil, err
	}
	defer mw.Close()
	return res, mw.Write(gitimport.Commit{Ref: ref, RefOnly: true})
}

func (r *refResult) line() string {
	if r.Deleted {
		return fmt.Sprintf("c4: %s deleted", r.Ref)
	}
	return fmt.Sprintf("c4: %s at %s: %d commits imported, view %s (%.0fms)", r.Ref, short(r.Head), len(r.Commits), r.View, r.TotalMs)
}

func msSince(t time.Time) float64 { return float64(time.Since(t).Microseconds()) / 1000 }

func isZero(sha string) bool { return sha != "" && strings.Trim(sha, "0") == "" }

// postReceive reads a post-receive hook's standard input ("<old> <new>
// <ref>" per updated ref) and imports each ref's new commits. Installed in
// a self-hosted remote, it makes the push itself publish the views: git
// waits for the hook, so `git push` returns after the views are stored.
func (s *importService) postReceive(ctx context.Context, in io.Reader, out io.Writer) error {
	sc := bufio.NewScanner(in)
	for sc.Scan() {
		f := strings.Fields(sc.Text())
		if len(f) != 3 {
			continue
		}
		newSHA, ref := f[1], f[2]
		var res *refResult
		var err error
		if isZero(newSHA) {
			res, err = s.deleteRef(ref)
		} else {
			res, err = s.importRef(ctx, ref, newSHA, true)
		}
		if err != nil {
			return fmt.Errorf("%s: %w", ref, err)
		}
		fmt.Fprintln(out, res.line())
	}
	return sc.Err()
}

// pushEvent is the part of a push webhook the listener reads. GitHub,
// GitLab and Gitea push payloads all carry ref and after.
type pushEvent struct {
	Repo  string `json:"repo"`
	Ref   string `json:"ref"`
	After string `json:"after"`
}

// listen serves:
//
//	POST /import          a push webhook: {"ref": ..., "after": ..., "repo": ...}
//	GET  /refs            each ref's commit and view
//	GET  /commits/<sha>   the mapping line of a commit
//
// Every request must carry a GitHub signature (X-Hub-Signature-256), a
// GitLab token (X-Gitlab-Token), or "Authorization: Bearer <secret>". With
// no secret the listener does not start: a push webhook that checks
// nothing lets anyone who reaches it make the importer fetch and write the
// project's store, and its reads give out the project's listing.
func (s *importService) listen(ctx context.Context, addr, secret string) error {
	if secret == "" {
		return errors.New("import-git --listen needs a webhook secret: set C4_WEBHOOK_SECRET (or the variable --webhook-secret-env names) to the secret the git host signs or sends with each push")
	}
	srv := &http.Server{Addr: addr, Handler: s.handler(secret), ReadHeaderTimeout: 10 * time.Second}
	go func() {
		<-ctx.Done()
		srv.Shutdown(context.Background())
	}()
	log.Printf("import-git: listening on %s for %s", addr, s.name)
	if err := srv.ListenAndServe(); !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}

func (s *importService) handler(secret string) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("POST /import", func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		if ev := r.Header.Get("X-GitHub-Event"); ev != "" && ev != "push" {
			w.WriteHeader(http.StatusAccepted)
			fmt.Fprintf(w, "ignored %s event\n", ev)
			return
		}
		var ev pushEvent
		if err := json.Unmarshal(body, &ev); err != nil || ev.Ref == "" {
			http.Error(w, "want a JSON body with ref (and after)", http.StatusBadRequest)
			return
		}
		if ev.Repo != "" && ev.Repo != s.name {
			http.Error(w, "this listener imports "+s.name, http.StatusNotFound)
			return
		}
		// The import outlives a client that stops waiting.
		var res *refResult
		if isZero(ev.After) {
			res, err = s.deleteRef(ev.Ref)
		} else {
			res, err = s.importRef(context.WithoutCancel(r.Context()), ev.Ref, ev.After, true)
		}
		if err != nil {
			log.Printf("import %s: %v", ev.Ref, err)
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		log.Print(res.line())
		writeJSON(w, res)
	})
	// The chain of a ref, as c4 split reads it; with ?full=1 its base is
	// written out in full, as c4 log needs (DESIGN.md section 2.3).
	mux.HandleFunc("GET /chains/{ref...}", func(w http.ResponseWriter, r *http.Request) {
		// Served as the mapping records it: the file when it is that chain,
		// and otherwise the chain made from the stored changesets. A reader
		// never gets a file a crash tore, or one an import is half way
		// through appending to.
		ref := r.PathValue("ref")
		m, err := gitimport.ReadMapping(s.out)
		var data []byte
		if err == nil {
			ref = refNamed(m, ref)
			data, err = gitimport.RecordedChainBytes(r.Context(), s.chainPath(ref), s.base.Records, m, ref)
		}
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		if data == nil {
			http.NotFound(w, r)
			return
		}
		if r.URL.Query().Get("full") != "" {
			if data, err = view.ExportChain(r.Context(), data, s.base.Records); err != nil {
				http.Error(w, err.Error(), http.StatusInternalServerError)
				return
			}
		}
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		w.Write(data)
	})
	mux.HandleFunc("GET /refs", func(w http.ResponseWriter, r *http.Request) {
		m, err := gitimport.ReadMapping(s.out)
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		views := gitimport.KnownViews(m)
		chains := gitimport.ChainsRecorded(m)
		out := map[string]map[string]string{}
		for ref, sha := range gitimport.LastByRef(m) {
			if sha == "" {
				continue
			}
			out[ref] = map[string]string{"commit": sha, "view": views[sha].String()}
			// Lines of the ref's chain are missing from the mapping, and
			// the commits they recorded are no longer published.
			if n := chains[ref].MissingBefore; n != 0 {
				out[ref]["chainMissingBefore"] = strconv.Itoa(n)
			}
		}
		writeJSON(w, out)
	})
	mux.HandleFunc("GET /commits/{sha}", func(w http.ResponseWriter, r *http.Request) {
		m, err := gitimport.ReadMapping(s.out)
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		sha := r.PathValue("sha")
		for i := len(m) - 1; i >= 0; i-- {
			if m[i].Commit == sha && !m[i].RefOnly {
				writeJSON(w, m[i])
				return
			}
		}
		http.NotFound(w, r)
	})
	// Every route needs the secret, the reads as well as the push: /chains
	// gives the project's whole listing, and a listener that takes pushes
	// from a hosted git service is reachable from outside.
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(io.LimitReader(r.Body, 25<<20))
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		if !authorized(r, body, secret) {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		r.Body = io.NopCloser(bytes.NewReader(body))
		mux.ServeHTTP(w, r)
	})
}

// authorized says whether a push request carries secret. An empty secret
// authorizes nothing (listen refuses to start without one).
func authorized(r *http.Request, body []byte, secret string) bool {
	if secret == "" {
		return false
	}
	if sig := r.Header.Get("X-Hub-Signature-256"); sig != "" {
		mac := hmac.New(sha256.New, []byte(secret))
		mac.Write(body)
		want := "sha256=" + hex.EncodeToString(mac.Sum(nil))
		return hmac.Equal([]byte(sig), []byte(want))
	}
	tok := r.Header.Get("X-Gitlab-Token")
	if tok == "" {
		tok = strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
	}
	return tok != "" && subtle.ConstantTimeCompare([]byte(tok), []byte(secret)) == 1
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	enc.Encode(v)
}

// signImport signs and stores the import record of one commit: the git
// commit, the view it became and the changeset over its parent's view.
func (s *importService) signImport(ctx context.Context, ref string, c gitimport.Commit) (c4.ID, error) {
	subjects := []provenance.Subject{
		provenance.SubjectFor("view", c.View),
		{Name: "git:" + s.name + "@" + c.Commit, Digest: map[string]string{"gitCommit": c.Commit}},
	}
	if !c.Changeset.IsNil() {
		subjects = append(subjects, provenance.SubjectFor("changeset", c.Changeset))
	}
	pred := map[string]any{"repository": s.name, "commit": c.Commit, "ref": ref, "parent": c.Parent,
		"parentView": c.ParentView.String(), "base": c.Base, "files": c.Files,
		"added": c.Added, "modified": c.Modified, "deleted": c.Deleted, "importer": "c4-operator import-git " + version}
	rec, err := provenance.SignStatement(ctx, s.signer, provenance.PredicateImport, subjects, pred, time.Now())
	if err != nil {
		return c4.ID{}, fmt.Errorf("import record: %w", err)
	}
	id := c4.Identify(bytes.NewReader(rec))
	if _, err := s.base.Sink.Put(ctx, id, int64(len(rec)), bytes.NewReader(rec)); err != nil {
		return c4.ID{}, fmt.Errorf("import record: %w", err)
	}
	return id, nil
}

// remoteSigner obtains a certificate from the farm's issuer for the
// identity the token file proves (a service account token with audience
// c4-signer, for example from kubectl create token).
func remoteSigner(ctx context.Context, url, tokenFile string) (*provenance.Signer, error) {
	if url == "" {
		return nil, nil
	}
	if tokenFile == "" {
		return nil, errors.New("--signer needs --sign-token-file: a service account token with audience c4-signer")
	}
	token := func() (string, error) {
		b, err := os.ReadFile(tokenFile)
		if err != nil {
			return "", err
		}
		return strings.TrimSpace(string(b)), nil
	}
	return provenance.NewSigner(ctx, provenance.RemoteIssuer(url, token, nil))
}
