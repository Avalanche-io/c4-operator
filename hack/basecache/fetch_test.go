package basecache

import (
	"bytes"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

const ecrImage = "public.ecr.aws/docker/library/base:1@" + pin

// fakeSkopeo puts a skopeo on PATH that logs each source it is asked for,
// refuses a reference with both a tag and a digest as the real one does,
// refuses the sources listed in FAIL (one per line), and otherwise copies
// testdata/layout to the destination, as if the source had served the pin.
func fakeSkopeo(t *testing.T, fail ...string) (log string) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("a shell script stands in for skopeo")
	}
	bin := t.TempDir()
	log = filepath.Join(bin, "asked")
	failFile := filepath.Join(bin, "fail")
	os.WriteFile(failFile, []byte(strings.Join(fail, "\n")+"\n"), 0o644)
	layout, err := filepath.Abs("testdata/layout")
	if err != nil {
		t.Fatal(err)
	}
	script := `#!/bin/sh
src="" dst=""
for a in "$@"; do
  case "$a" in
  docker://*) src=${a#docker://} ;;
  oci:*) dst=${a#oci:}; dst=${dst%:*} ;;
  esac
done
echo "$src" >> ` + log + `
last=${src##*/}
case "$last" in
*:*@*) echo "time=x level=fatal msg=\"Invalid source name docker://$src: Docker references with both a tag and digest are currently not supported\"" >&2; exit 1 ;;
esac
grep -qxF "$src" ` + failFile + ` && { echo "time=x level=fatal msg=\"refused\"" >&2; exit 1; }
mkdir -p "$dst" && cp -R ` + layout + `/. "$dst"/
`
	if err := os.WriteFile(filepath.Join(bin, "skopeo"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	return log
}

func fetch(t *testing.T) (string, int, string) {
	t.Helper()
	script, err := filepath.Abs("../base-cache.sh")
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	cmd := exec.Command("bash", script, "fetch", dir, ecrImage)
	cmd.Env = append(os.Environ(), "BASE_CACHE_RETRY=0")
	var errb bytes.Buffer
	cmd.Stderr = &errb
	err = cmd.Run()
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		return errb.String(), ee.ExitCode(), dir
	}
	if err != nil {
		t.Fatal(err)
	}
	return errb.String(), 0, dir
}

func lines(t *testing.T, path string) []string {
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return strings.Fields(string(b))
}

var (
	fromECR    = "public.ecr.aws/docker/library/base@" + pin
	fromHub    = "docker.io/library/base@" + pin
	fromMirror = "mirror.gcr.io/library/base@" + pin
)

// The pin's digest is asked for alone, never with its tag, and the first
// source that serves it is the one used.
func TestTheFetchAsksForTheDigestAlone(t *testing.T) {
	log := fakeSkopeo(t)
	errOut, code, _ := fetch(t)
	if code != 0 {
		t.Fatalf("exit %d\n%s", code, errOut)
	}
	if got := strings.Join(lines(t, log), " "); got != fromECR {
		t.Errorf("asked for %s, want %s alone", got, fromECR)
	}
	if !strings.Contains(errOut, "fetched from "+fromECR) || !strings.Contains(errOut, "link 3 ") {
		t.Errorf("the output does not name the source and the chain:\n%s", errOut)
	}
}

// A source that refuses is tried twice, then the next; the log names the
// one that answered.
func TestTheFetchFallsBackToWhoeverServesTheDigest(t *testing.T) {
	log := fakeSkopeo(t, fromECR, fromHub)
	errOut, code, _ := fetch(t)
	if code != 0 {
		t.Fatalf("exit %d\n%s", code, errOut)
	}
	want := []string{fromECR, fromECR, fromHub, fromHub, fromMirror}
	if got := lines(t, log); strings.Join(got, " ") != strings.Join(want, " ") {
		t.Errorf("asked for\n  %s\nwant\n  %s", strings.Join(got, "\n  "), strings.Join(want, "\n  "))
	}
	if !strings.Contains(errOut, "fetched from "+fromMirror) {
		t.Errorf("the output does not name mirror.gcr.io as the source:\n%s", errOut)
	}
}

// When no source serves it, the fetch fails naming every source, and says
// it is not a test failure.
func TestTheFetchFailsWhenNoSourceServesIt(t *testing.T) {
	fakeSkopeo(t, fromECR, fromHub, fromMirror)
	errOut, code, _ := fetch(t)
	if code == 0 {
		t.Fatalf("the fetch succeeded:\n%s", errOut)
	}
	for _, s := range []string{"no source served", fromECR, fromHub, fromMirror, "not a test failure"} {
		if !strings.Contains(errOut, s) {
			t.Errorf("the failure lacks %q:\n%s", s, errOut)
		}
	}
}
