// Package basecache tests hack/base-cache.sh's chain from a pinned
// reference to the image a run uses, with no Docker and no registry: a tiny
// OCI image layout in testdata (an index of two platforms, each manifest's
// config, one layer) stands in for a fetched base.
package basecache

import (
	"bytes"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

const (
	pin    = "sha256:8440efb37cefe1d5e0564e8b22d2e3c3a3368294874e31a7c11d5f4f6303a0bd"
	amdCfg = "sha256:52ce5d84a9839c89a1ee2ef88889e9c2d7bc9bd120026f03a94be47cc235b9b3"
	diffID = "sha256:7d9bcc13e6a37a9d88c115f4dd3f3788c7c3ef33feebe1e56d2b60e272187045"
	image  = "example.org/base:1@" + pin
)

// chain runs base-cache.sh chain on layout with args, in env, and returns
// its stdout, stderr and exit code.
func chain(t *testing.T, layout string, env []string, args ...string) (string, string, int) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("a shell script")
	}
	script, err := filepath.Abs("../base-cache.sh")
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("bash", append([]string{script, "chain", layout, image}, args...)...)
	cmd.Env = append(os.Environ(), env...)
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

// copyLayout copies testdata/layout into a fresh folder of the test's own.
func copyLayout(t *testing.T) string {
	t.Helper()
	dst := t.TempDir()
	err := filepath.Walk("testdata/layout", func(p string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel("testdata/layout", p)
		to := filepath.Join(dst, rel)
		if info.IsDir() {
			return os.MkdirAll(to, 0o755)
		}
		in, err := os.Open(p)
		if err != nil {
			return err
		}
		defer in.Close()
		out, err := os.Create(to)
		if err != nil {
			return err
		}
		defer out.Close()
		_, err = io.Copy(out, in)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return dst
}

// tamper appends a byte to the blob named digest, so it no longer hashes
// to its name.
func tamper(t *testing.T, layout, digest string) {
	t.Helper()
	p := filepath.Join(layout, "blobs", "sha256", strings.TrimPrefix(digest, "sha256:"))
	f, err := os.OpenFile(p, os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	f.Write([]byte(" "))
	f.Close()
}

// manifestOf is the digest the index names for linux/amd64, read from the
// chain's own output on the good layout.
func manifestOf(t *testing.T) string {
	out, errOut, code := chain(t, "testdata/layout", nil)
	if code != 0 {
		t.Fatalf("the good layout: exit %d\n%s%s", code, out, errOut)
	}
	for _, l := range strings.Split(out, "\n") {
		if d, ok := strings.CutPrefix(l, "manifest "); ok {
			return d
		}
	}
	t.Fatalf("no manifest line:\n%s", out)
	return ""
}

func TestTheChainHolds(t *testing.T) {
	out, errOut, code := chain(t, "testdata/layout", nil, amdCfg, `["`+diffID+`"]`)
	if code != 0 {
		t.Fatalf("exit %d\n%s%s", code, out, errOut)
	}
	for _, want := range []string{"link 1 ", "link 2 ", "link 3 ", "link 4 ", "link 5 ", "config " + amdCfg} {
		if !strings.Contains(out, want) {
			t.Errorf("the output lacks %q:\n%s", want, out)
		}
	}
}

func TestEachBrokenLinkIsNamed(t *testing.T) {
	man := manifestOf(t)
	for _, c := range []struct {
		name string
		prep func(t *testing.T, layout string)
		args []string
		env  []string
		link string
	}{
		{"the index", func(t *testing.T, l string) { tamper(t, l, pin) }, nil, nil, "link 1"},
		{"the platform's manifest", func(t *testing.T, l string) { tamper(t, l, man) }, nil, nil, "link 2"},
		{"the config", func(t *testing.T, l string) { tamper(t, l, amdCfg) }, nil, nil, "link 3"},
		{"another image in the daemon", nil, []string{"sha256:" + strings.Repeat("0", 64), `["` + diffID + `"]`}, nil, "link 4"},
		{"other layers in the daemon", nil, []string{amdCfg, `["sha256:` + strings.Repeat("1", 64) + `"]`}, nil, "link 5"},
		{"the other platform's image", nil, []string{amdCfg, `["` + diffID + `"]`}, []string{"PLATFORM=linux/arm64"}, "link 4"},
	} {
		t.Run(c.name, func(t *testing.T) {
			layout := "testdata/layout"
			if c.prep != nil {
				layout = copyLayout(t)
				c.prep(t, layout)
			}
			out, errOut, code := chain(t, layout, c.env, c.args...)
			if code == 0 {
				t.Fatalf("the chain held:\n%s", out)
			}
			if !strings.Contains(errOut, c.link+" (") {
				t.Errorf("the failure does not name %s:\n%s%s", c.link, out, errOut)
			}
			if !strings.Contains(out, c.link+" ") || !strings.Contains(out, "want ") {
				t.Errorf("the failing link's two values are not printed:\n%s", out)
			}
		})
	}
}
