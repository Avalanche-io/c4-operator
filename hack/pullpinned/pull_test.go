// Package pullpinned tests hack/pull-pinned.sh against a stand-in docker:
// which sources it asks, in what order, and what it prints.
package pullpinned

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

const (
	pin    = "sha256:69447917796609cfd4bc55d0e4989e311549510ca3c5ee4eb768e25dce5f78bc"
	image  = "public.ecr.aws/docker/library/alpine:3.25@" + pin
	ecr    = "public.ecr.aws/docker/library/alpine@" + pin
	mirror = "mirror.gcr.io/library/alpine@" + pin
	hub    = "docker.io/library/alpine@" + pin
)

// fakeDocker puts a docker on PATH that logs each pull, refuses the
// references listed in fail, and holds the ones listed in local.
func fakeDocker(t *testing.T, local []string, fail ...string) (log string) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("a shell script stands in for docker")
	}
	bin := t.TempDir()
	log = filepath.Join(bin, "pulls")
	os.WriteFile(log, nil, 0o644)
	failFile, localFile := filepath.Join(bin, "fail"), filepath.Join(bin, "local")
	os.WriteFile(failFile, []byte(strings.Join(fail, "\n")+"\n"), 0o644)
	os.WriteFile(localFile, []byte(strings.Join(local, "\n")+"\n"), 0o644)
	script := `#!/bin/sh
case "$1 $2" in
"image inspect") grep -qxF "$3" ` + localFile + `; exit $? ;;
esac
[ "$1" = pull ] || { echo "unexpected: docker $*" >&2; exit 2; }
ref=$3
echo "$ref" >> ` + log + `
grep -qxF "$ref" ` + failFile + ` && { echo "Error response from daemon: toomanyrequests" >&2; exit 1; }
exit 0
`
	if err := os.WriteFile(filepath.Join(bin, "docker"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	return log
}

func run(t *testing.T, ref string) (string, string, int) {
	t.Helper()
	script, err := filepath.Abs("../pull-pinned.sh")
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("bash", script, ref)
	cmd.Env = append(os.Environ(), "PULL_PINNED_RETRY=0")
	var out, errb bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errb
	err = cmd.Run()
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		return out.String(), errb.String(), ee.ExitCode()
	}
	if err != nil {
		t.Fatal(err)
	}
	return out.String(), errb.String(), 0
}

func pulls(t *testing.T, log string) string {
	b, err := os.ReadFile(log)
	if err != nil {
		t.Fatal(err)
	}
	return strings.Join(strings.Fields(string(b)), " ")
}

func TestWhoeverServesTheDigestIsUsed(t *testing.T) {
	for _, c := range []struct {
		name   string
		fail   []string
		pulls  []string
		answer string
	}{
		{"ECR Public answers", nil, []string{ecr}, ecr},
		{"ECR Public refuses", []string{ecr}, []string{ecr, ecr, mirror}, mirror},
		{"ECR Public and the mirror refuse", []string{ecr, mirror}, []string{ecr, ecr, mirror, mirror, hub}, hub},
	} {
		t.Run(c.name, func(t *testing.T) {
			log := fakeDocker(t, nil, c.fail...)
			out, errOut, code := run(t, image)
			if code != 0 {
				t.Fatalf("exit %d\n%s", code, errOut)
			}
			if got := strings.TrimSpace(out); got != c.answer {
				t.Errorf("printed %q, want %q", got, c.answer)
			}
			if got, want := pulls(t, log), strings.Join(c.pulls, " "); got != want {
				t.Errorf("pulled\n  %s\nwant\n  %s", got, want)
			}
			if !strings.Contains(errOut, "pulled from "+c.answer) {
				t.Errorf("stderr does not name the source:\n%s", errOut)
			}
		})
	}
}

func TestNoSourceServesIt(t *testing.T) {
	fakeDocker(t, nil, ecr, mirror, hub)
	out, errOut, code := run(t, image)
	if code != 1 || out != "" {
		t.Fatalf("exit %d, stdout %q; want 1 and nothing", code, out)
	}
	for _, s := range []string{"no source served", ecr, mirror, hub, "not a test"} {
		if !strings.Contains(errOut, s) {
			t.Errorf("stderr lacks %q:\n%s", s, errOut)
		}
	}
}

func TestAnImageAlreadyHereIsNotPulled(t *testing.T) {
	log := fakeDocker(t, []string{mirror})
	out, errOut, code := run(t, image)
	if code != 0 || strings.TrimSpace(out) != mirror {
		t.Fatalf("exit %d, stdout %q\n%s", code, out, errOut)
	}
	if got := pulls(t, log); got != "" {
		t.Errorf("pulled %s; want nothing", got)
	}
}

func TestOtherRegistriesHaveOneSource(t *testing.T) {
	ref := "gcr.io/distroless/static-debian12:latest@" + pin
	log := fakeDocker(t, nil, "gcr.io/distroless/static-debian12@"+pin)
	_, _, code := run(t, ref)
	if code != 1 {
		t.Fatalf("exit %d, want 1", code)
	}
	if got := pulls(t, log); got != "gcr.io/distroless/static-debian12@"+pin+" gcr.io/distroless/static-debian12@"+pin {
		t.Errorf("pulled %s", got)
	}
}

func TestAnUnpinnedImageIsRefused(t *testing.T) {
	log := fakeDocker(t, nil)
	_, errOut, code := run(t, "alpine:3.25")
	if code != 1 || !strings.Contains(errOut, "not pinned by digest") {
		t.Fatalf("exit %d\n%s", code, errOut)
	}
	if got := pulls(t, log); got != "" {
		t.Errorf("pulled %s", got)
	}
}
