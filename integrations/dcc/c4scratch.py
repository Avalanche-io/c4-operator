"""A scratch HOME and C4 store for every DCC test, failing closed.

Each DCC folder's tests/conftest.py imports ``c4_scratch`` (and so does
integrations/dcc/conftest.py), so it holds however the tests are run: all
of integrations/dcc at once, or one folder alone, where pytest reads only
that folder's conftest. A C4 program started by a test with HOME,
USERPROFILE or C4_STORE outside the test's scratch folder or tmp_path fails
the test before it runs, and so does any program given one of them outside
those folders in its ``env=`` (a shell could start c4). A bare ``c4 FILE``
stores the file, so without this one test could write to the developer's
real store (it did, until this module).

What it can't see: a command string that sets the variable itself
(``sh -c "HOME=/x c4 FILE"``). Nothing here does that; don't."""

import os
import subprocess

import pytest

# The programs a test may run that read ~/.c4 or write to a C4 store.
C4_PROGRAMS = {"c4", "c4sh", "c4-operator"}


@pytest.fixture(autouse=True)
def c4_scratch(monkeypatch, tmp_path, tmp_path_factory):
    """HOME, USERPROFILE and C4_STORE in a scratch folder beside tmp_path
    (not in it: many tests scan tmp_path as a tree), auto-store off, and
    subprocess guarded. Its value is the scratch folder."""
    root = tmp_path_factory.mktemp("c4-scratch")
    home, store = root / "home", root / "store"
    home.mkdir()
    store.mkdir()
    for k, v in (("HOME", home), ("USERPROFILE", home), ("C4_STORE", store), ("C4_STORE_AUTO", "false")):
        monkeypatch.setenv(k, str(v))
    allowed = [os.path.realpath(d) + os.sep for d in (root, tmp_path)]
    original = subprocess.Popen

    class Guarded(original):
        c4_guard = True

        def __init__(self, args, *a, **kw):
            argv = args.split() if isinstance(args, str) else [os.fsdecode(x) for x in args]
            given = kw.get("env")
            if given is not None:
                # any program: an env= that names an outside home or store
                for k in ("HOME", "USERPROFILE", "C4_STORE"):
                    v = given.get(k, "")
                    if v and not any((os.path.realpath(v) + os.sep).startswith(p) for p in allowed):
                        pytest.fail(f"{argv[0] if argv else args} would run with {k}={v}, outside this "
                                    f"test's scratch folder: a test never hands a program a real home or store")
            if argv and os.path.basename(argv[0]) in C4_PROGRAMS:
                env = kw.get("env")
                env = os.environ if env is None else env
                for k in ("HOME", "USERPROFILE", "C4_STORE"):
                    v = env.get(k, "")
                    if not v or not any((os.path.realpath(v) + os.sep).startswith(p) for p in allowed):
                        pytest.fail(f"{argv[0]} would run with {k}={v or '(unset)'}, outside this test's "
                                    f"scratch folder: a C4 program never reads ~/.c4 or writes a real store "
                                    f"from a test")
            super().__init__(args, *a, **kw)

    monkeypatch.setattr(subprocess, "Popen", Guarded)
    return root
