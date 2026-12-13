import os
import sys

# a scratch HOME and C4 store, failing closed (integrations/dcc/c4scratch.py)
sys.path.insert(0, os.path.join(os.path.dirname(os.path.abspath(__file__)), "..", ".."))
from c4scratch import c4_scratch  # noqa: E402,F401  (an autouse fixture)


HERE = os.path.dirname(os.path.abspath(__file__))
for p in (HERE, os.path.join(HERE, "..", "scripts"), os.path.join(HERE, "..", "..", "c4submit", "src")):
    p = os.path.normpath(p)
    if p not in sys.path:
        sys.path.insert(0, p)

import fakemaya  # noqa: E402

fakemaya.install()

import pytest  # noqa: E402


@pytest.fixture(autouse=True)
def _fresh(monkeypatch, tmp_path):
    # Tests never read or write the artist's ID cache, or reach a real farm.
    monkeypatch.setenv("C4SUBMIT_CACHE", str(tmp_path / "ids.json"))
    for k in ("C4_HUD", "C4_HUD_TOKEN", "C4_HUD_TOKEN_FILE", "C4_PROJECT", "C4_SHOT", "C4_SHOT_PATTERN", "C4_ROOT",
              "SHOT", "C4_TOOL_PATH"):
        monkeypatch.delenv(k, raising=False)
    fakemaya.reset()
    yield
    fakemaya.reset()


@pytest.fixture(autouse=True)
def _usd_from_text(monkeypatch):
    # The fake carries no USD, and another folder's fake pxr may linger in
    # sys.modules: USD files are read as text, as without USD's Python.
    from c4submit import usd
    monkeypatch.setattr(usd, "_with_pxr", lambda path: None)
