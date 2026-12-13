"""The DCC tests never let a C4 program read the developer's ~/.c4 or write
to a real store: c4scratch.py's c4_scratch gives every test a HOME and a
C4_STORE in a scratch folder of its own, and fails a test that starts a C4
program with either pointing anywhere else."""

import os
import pwd
import subprocess
import sys

import pytest


def test_every_test_has_a_scratch_home_and_store(c4_scratch, tmp_path):
    for k in ("HOME", "USERPROFILE", "C4_STORE"):
        assert os.path.realpath(os.environ[k]).startswith(os.path.realpath(c4_scratch) + os.sep), k
    assert os.environ["C4_STORE_AUTO"] == "false"
    # beside tmp_path, not in it: a test that scans tmp_path sees only its own files
    assert not any(tmp_path.iterdir())


@pytest.mark.parametrize("prog", ["c4", "c4sh", "c4-operator", "/usr/local/bin/c4"])
@pytest.mark.parametrize("unset", ["HOME", "C4_STORE", "the real paths"])
def test_a_c4_program_outside_the_scratch_folder_fails_the_test(prog, unset):
    # never start the program at all unless the guard is in place
    assert getattr(subprocess.Popen, "c4_guard", False), "c4scratch's guard is not installed for this test"
    # an env= written without the scratch variables: the real HOME, or none
    env = {k: v for k, v in os.environ.items() if k != unset}
    if unset == "HOME":
        env["HOME"] = os.path.expanduser("~root")
    if unset == "the real paths":
        # the developer's own home and store, as an env= copied from a shell would carry them
        real = pwd.getpwuid(os.getuid()).pw_dir
        env.update(HOME=real, USERPROFILE=real, C4_STORE=os.path.join(real, ".c4", "store"))
    with pytest.raises(pytest.fail.Exception, match="outside this test's scratch folder"):
        subprocess.run([prog, "id", "nothing"], env=env, capture_output=True)


def test_other_programs_run_as_before():
    out = subprocess.run([sys.executable, "-c", "print('ok')"], capture_output=True, text=True, check=True)
    assert out.stdout.strip() == "ok"


def _outside(tmp_path):
    # a folder outside the scratch folder and tmp_path, standing in for a real home
    d = tmp_path.parent / (tmp_path.name + "-outside")
    d.mkdir(exist_ok=True)
    return str(d)


@pytest.mark.parametrize("var", ["HOME", "USERPROFILE", "C4_STORE"])
def test_any_program_given_an_outside_home_or_store_fails_the_test(tmp_path, var):
    # a shell could start c4 and is not c4 by name, so the env= it is given is
    # what's checked; the command here does nothing, so a missing guard harms nothing
    assert getattr(subprocess.Popen, "c4_guard", False), "c4scratch's guard is not installed for this test"
    env = dict(os.environ, **{var: _outside(tmp_path)})
    with pytest.raises(pytest.fail.Exception, match="outside this test's scratch folder"):
        subprocess.run(["sh", "-c", "exit 0"], env=env, capture_output=True)


def test_a_program_given_its_own_home_in_tmp_path_runs(tmp_path):
    # as the DCC tool tests give a fake application's home
    env = dict(os.environ, HOME=str(tmp_path))
    out = subprocess.run([sys.executable, "-c", "import os; print(os.environ['HOME'])"], env=env,
                         capture_output=True, text=True, check=True)
    assert out.stdout.strip() == str(tmp_path)


def test_a_program_given_no_home_runs():
    out = subprocess.run([sys.executable, "-c", "print('ok')"], env={"PATH": os.environ.get("PATH", "")},
                         capture_output=True, text=True, check=True)
    assert out.stdout.strip() == "ok"
