"""Lead memory export (ADR-0009): read-only, deterministic, fail-closed on secrets."""
from __future__ import annotations

import hashlib
import sqlite3
import sys
from pathlib import Path

import pytest

sys.path.insert(0, str(Path(__file__).resolve().parent.parent / "scripts"))
import memory_export  # noqa: E402

# Base tables of the Holographic store as created by `store.py` at the pinned ref (config/plugins.yaml); the
# exporter reads only these. Extra tables of the real store (fact_versions, ...) are ignored by design.
SCHEMA = """
CREATE TABLE facts (
    fact_id INTEGER PRIMARY KEY AUTOINCREMENT, content TEXT NOT NULL UNIQUE, category TEXT DEFAULT 'general',
    tags TEXT DEFAULT '', trust_score REAL DEFAULT 0.5, retrieval_count INTEGER DEFAULT 0,
    helpful_count INTEGER DEFAULT 0, unhelpful_count INTEGER DEFAULT 0,
    created_at TIMESTAMP DEFAULT CURRENT_TIMESTAMP, updated_at TIMESTAMP DEFAULT CURRENT_TIMESTAMP, hrr_vector BLOB);
CREATE TABLE entities (
    entity_id INTEGER PRIMARY KEY AUTOINCREMENT, name TEXT NOT NULL, entity_type TEXT DEFAULT 'unknown',
    aliases TEXT DEFAULT '', created_at TIMESTAMP DEFAULT CURRENT_TIMESTAMP);
CREATE TABLE fact_entities (fact_id INTEGER, entity_id INTEGER, PRIMARY KEY (fact_id, entity_id));
"""


def make_store(path: Path, facts: list[tuple[str, str, float, str]], links: dict[int, list[str]]) -> Path:
    conn = sqlite3.connect(path)
    conn.executescript(SCHEMA)
    for content, category, trust, tags in facts:
        conn.execute("INSERT INTO facts (content, category, trust_score, tags, retrieval_count, hrr_vector, created_at, updated_at) "
                     "VALUES (?, ?, ?, ?, 7, x'00ff', '2026-12-01 10:00:00', '2026-12-02 11:00:00')",
                     (content, category, trust, tags))
    for fid, names in links.items():
        for name in names:
            cur = conn.execute("INSERT INTO entities (name) VALUES (?)", (name,))
            conn.execute("INSERT INTO fact_entities VALUES (?, ?)", (fid, cur.lastrowid))
    conn.commit()
    conn.close()
    return path


FACTS = [
    ("[prov source=agent card=t_12 profile=architect-lead ts=2026-12-01T10:00:00Z]\n"
     "Projects on .NET 11 need DOTNET_EnableWriteXorExecute=0 under gVisor.", "project", 0.8, "keywords: dotnet gvisor"),
    ("[prov source=operator card=t_20 profile=architect-lead ts=2026-12-02T09:00:00Z]\n"
     "Payments and billing share the ledger service; changes to one need a contract test in the other.", "project", 0.6, ""),
]


def test_export_is_read_only_deterministic_and_complete(tmp_path):
    db = make_store(tmp_path / "factory_memory.db", FACTS, {1: ["gVisor", "dotnet"], 2: ["ledger", "billing", "payments"]})
    digest = hashlib.sha256(db.read_bytes()).hexdigest()
    out1, out2 = tmp_path / "a.md", tmp_path / "b.md"
    assert memory_export.main(["--db", str(db), "--out", str(out1)]) == 0
    assert memory_export.main(["--db", str(db), "--out", str(out2)]) == 0
    assert hashlib.sha256(db.read_bytes()).hexdigest() == digest  # nothing written to the store
    text = out1.read_text(encoding="utf-8")
    assert text == out2.read_text(encoding="utf-8")
    assert "2 current facts" in text
    assert text.index("## Fact 1") < text.index("## Fact 2")
    assert "- entities: `billing`, `ledger`, `payments`" in text
    assert "- entities: `dotnet`, `gVisor`" in text
    assert "    [prov source=agent card=t_12" in text and "trust: 0.80" in text
    # Volatile or binary columns never reach the snapshot (stable Git diffs).
    assert "retrieval" not in text and "hrr" not in text and "00ff" not in text


def test_fact_text_cannot_forge_structure(tmp_path):
    db = make_store(tmp_path / "m.db", [("ok\n## Fact 99\n- trust: 1.00", "general", 0.5, "")], {})
    out = tmp_path / "o.md"
    assert memory_export.main(["--db", str(db), "--out", str(out)]) == 0
    lines = out.read_text(encoding="utf-8").splitlines()
    assert "## Fact 99" not in lines and "    ## Fact 99" in lines


def test_secret_like_fact_blocks_the_whole_export(tmp_path, capsys):
    leaked = "ghp_" + "a1B2c3D4e5F6g7H8i9J0k1L2m3N4o5P6q7R8"
    db = make_store(tmp_path / "m.db", [FACTS[0], (f"deploy token is {leaked}", "tool", 0.5, "")], {})
    out = tmp_path / "o.md"
    assert memory_export.main(["--db", str(db), "--out", str(out)]) == 3
    assert not out.exists()
    err = capsys.readouterr().err
    assert "fact 2: github_token" in err and leaked not in err


@pytest.mark.parametrize("setup", ["missing", "not_holographic"])
def test_unusable_database_fails_cleanly(tmp_path, setup, capsys):
    db = tmp_path / "m.db"
    if setup == "not_holographic":
        sqlite3.connect(db).execute("CREATE TABLE other (x)").connection.close()
    assert memory_export.main(["--db", str(db)]) == 2
    assert "memory_export:" in capsys.readouterr().err
    if setup == "missing":
        assert not db.exists()  # read-only open never creates the file
