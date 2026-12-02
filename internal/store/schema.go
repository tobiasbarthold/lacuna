package store

// migrations are applied in order; PRAGMA user_version records how many ran.
// Never edit a released migration – append a new one.
var migrations = []string{
	// 1: full schema (feed, catalog, graph, vectors, scores, local-only, meta).
	`
CREATE TABLE meta (
	key   TEXT PRIMARY KEY,
	value TEXT NOT NULL
);

-- Feed entries. id is the canonical key (arxiv:<id>, gh:owner/repo, hf:model/<id>, url:<sha1>, ...).
-- fields/tags/authors/source_ids/signals are JSON (arrays / object).
CREATE TABLE items (
	id            TEXT PRIMARY KEY,
	kind          TEXT NOT NULL,
	title         TEXT NOT NULL DEFAULT '',
	summary       TEXT NOT NULL DEFAULT '',
	url           TEXT NOT NULL DEFAULT '',
	canon_url     TEXT NOT NULL DEFAULT '',
	published_at  INTEGER NOT NULL DEFAULT 0, -- unix seconds
	fields        TEXT NOT NULL DEFAULT '[]',
	tags          TEXT NOT NULL DEFAULT '[]',
	authors       TEXT NOT NULL DEFAULT '[]',
	source_ids    TEXT NOT NULL DEFAULT '[]',
	license       TEXT NOT NULL DEFAULT '',
	signals       TEXT NOT NULL DEFAULT '{}', -- latest value per signal name
	first_seen_at INTEGER NOT NULL DEFAULT 0,
	updated_at    INTEGER NOT NULL DEFAULT 0
);
CREATE INDEX items_published ON items(published_at);
CREATE INDEX items_first_seen ON items(first_seen_at);
CREATE INDEX items_kind ON items(kind);
CREATE INDEX items_canon_url ON items(canon_url);

-- Other keys an item is known under (alternate ids, url:<sha1> of canonical URLs).
CREATE TABLE item_aliases (
	alias   TEXT PRIMARY KEY,
	item_id TEXT NOT NULL
);
CREATE INDEX item_aliases_item ON item_aliases(item_id);

-- One row per source occurrence (cross-source count is a ranking feature).
CREATE TABLE item_sources (
	item_id    TEXT NOT NULL,
	source     TEXT NOT NULL,
	source_ref TEXT NOT NULL,
	seen_at    INTEGER NOT NULL,
	PRIMARY KEY (item_id, source, source_ref)
);
CREATE INDEX item_sources_source ON item_sources(source, seen_at);

-- Signal time series.
CREATE TABLE signals (
	item_id     TEXT NOT NULL,
	name        TEXT NOT NULL,
	value       REAL NOT NULL,
	observed_at INTEGER NOT NULL,
	PRIMARY KEY (item_id, name, observed_at)
);

-- Open-problem catalog.
CREATE TABLE problems (
	id          TEXT PRIMARY KEY,
	title       TEXT NOT NULL DEFAULT '',
	statement   TEXT NOT NULL DEFAULT '',
	fields      TEXT NOT NULL DEFAULT '[]',
	tags        TEXT NOT NULL DEFAULT '[]',
	status      TEXT NOT NULL DEFAULT 'unknown',
	source      TEXT NOT NULL DEFAULT '',
	source_url  TEXT NOT NULL DEFAULT '',
	license     TEXT NOT NULL DEFAULT '',
	attribution TEXT NOT NULL DEFAULT '',
	prize       TEXT NOT NULL DEFAULT '',
	prize_usd   REAL NOT NULL DEFAULT 0,
	difficulty  TEXT NOT NULL DEFAULT '',
	lean_name   TEXT NOT NULL DEFAULT '',
	meta        TEXT NOT NULL DEFAULT '{}',
	created_at  INTEGER NOT NULL DEFAULT 0,
	updated_at  INTEGER NOT NULL DEFAULT 0
);
CREATE INDEX problems_source ON problems(source);
CREATE INDEX problems_status ON problems(status);

-- Merged duplicate problems -> canonical id.
CREATE TABLE problem_aliases (
	alias      TEXT PRIMARY KEY,
	problem_id TEXT NOT NULL
);
CREATE INDEX problem_aliases_problem ON problem_aliases(problem_id);

-- Graph edges between items and/or problems.
CREATE TABLE edges (
	src        TEXT NOT NULL,
	dst        TEXT NOT NULL,
	type       TEXT NOT NULL,
	weight     REAL NOT NULL DEFAULT 1,
	origin     TEXT NOT NULL,
	created_at INTEGER NOT NULL DEFAULT 0,
	PRIMARY KEY (src, dst, type, origin)
);
CREATE INDEX edges_dst ON edges(dst);

-- Embedding vectors (float16/int8 blobs).
CREATE TABLE vectors (
	owner_kind TEXT NOT NULL, -- item | problem
	owner_id   TEXT NOT NULL,
	model      TEXT NOT NULL,
	dim        INTEGER NOT NULL,
	blob       BLOB NOT NULL,
	PRIMARY KEY (owner_kind, owner_id, model)
);

-- Global ranking outputs shipped in the snapshot.
CREATE TABLE scores (
	owner_kind  TEXT NOT NULL,
	owner_id    TEXT NOT NULL,
	scorer      TEXT NOT NULL,
	value       REAL NOT NULL,
	computed_at INTEGER NOT NULL,
	PRIMARY KEY (owner_kind, owner_id, scorer)
);
CREATE INDEX scores_scorer ON scores(scorer, value);

-- Local-only tables (never shipped in a snapshot; see LocalOnlyTables).
CREATE TABLE watchlist (
	owner_kind   TEXT NOT NULL,
	owner_id     TEXT NOT NULL,
	added_at     INTEGER NOT NULL,
	last_seen_at INTEGER NOT NULL DEFAULT 0,
	PRIMARY KEY (owner_kind, owner_id)
);
CREATE TABLE notes (
	id         INTEGER PRIMARY KEY AUTOINCREMENT,
	owner_kind TEXT NOT NULL,
	owner_id   TEXT NOT NULL,
	body       TEXT NOT NULL,
	created_at INTEGER NOT NULL,
	updated_at INTEGER NOT NULL
);
CREATE INDEX notes_owner ON notes(owner_kind, owner_id);
CREATE TABLE prefs (
	key   TEXT PRIMARY KEY,
	value TEXT NOT NULL
);
CREATE TABLE feedback (
	owner_kind TEXT NOT NULL,
	owner_id   TEXT NOT NULL,
	action     TEXT NOT NULL CHECK (action IN ('star', 'hide')),
	created_at INTEGER NOT NULL,
	PRIMARY KEY (owner_kind, owner_id)
);
CREATE TABLE llm_cache (
	key        TEXT PRIMARY KEY,
	backend    TEXT NOT NULL,
	model      TEXT NOT NULL,
	response   TEXT NOT NULL,
	created_at INTEGER NOT NULL
);

-- Full-text search (external content, kept in sync by triggers).
CREATE VIRTUAL TABLE items_fts USING fts5(
	title, summary, content='items', content_rowid='rowid',
	tokenize='porter unicode61 remove_diacritics 2'
);
CREATE TRIGGER items_ai AFTER INSERT ON items BEGIN
	INSERT INTO items_fts(rowid, title, summary) VALUES (new.rowid, new.title, new.summary);
END;
CREATE TRIGGER items_ad AFTER DELETE ON items BEGIN
	INSERT INTO items_fts(items_fts, rowid, title, summary) VALUES ('delete', old.rowid, old.title, old.summary);
END;
CREATE TRIGGER items_au AFTER UPDATE OF title, summary ON items BEGIN
	INSERT INTO items_fts(items_fts, rowid, title, summary) VALUES ('delete', old.rowid, old.title, old.summary);
	INSERT INTO items_fts(rowid, title, summary) VALUES (new.rowid, new.title, new.summary);
END;

CREATE VIRTUAL TABLE problems_fts USING fts5(
	title, statement, content='problems', content_rowid='rowid',
	tokenize='porter unicode61 remove_diacritics 2'
);
CREATE TRIGGER problems_ai AFTER INSERT ON problems BEGIN
	INSERT INTO problems_fts(rowid, title, statement) VALUES (new.rowid, new.title, new.statement);
END;
CREATE TRIGGER problems_ad AFTER DELETE ON problems BEGIN
	INSERT INTO problems_fts(problems_fts, rowid, title, statement) VALUES ('delete', old.rowid, old.title, old.statement);
END;
CREATE TRIGGER problems_au AFTER UPDATE OF title, statement ON problems BEGIN
	INSERT INTO problems_fts(problems_fts, rowid, title, statement) VALUES ('delete', old.rowid, old.title, old.statement);
	INSERT INTO problems_fts(rowid, title, statement) VALUES (new.rowid, new.title, new.statement);
END;
`,
	// 2: raw catalog records per source (every source reference of a merged problem,
	// with its own license/attribution); problems are rebuilt from these on each catalog crawl.
	`
CREATE TABLE problem_records (
	record_id   TEXT PRIMARY KEY,           -- the source's own problem id (lts:..., fc:..., erdos:..., wiki:..., opg:..., paper:...)
	source      TEXT NOT NULL,
	problem_id  TEXT NOT NULL DEFAULT '',   -- canonical problem after merging
	url         TEXT NOT NULL DEFAULT '',
	license     TEXT NOT NULL DEFAULT '',
	attribution TEXT NOT NULL DEFAULT '',
	data        TEXT NOT NULL DEFAULT '{}', -- the record as model.Problem JSON
	seen_at     INTEGER NOT NULL DEFAULT 0
);
CREATE INDEX problem_records_source ON problem_records(source);
CREATE INDEX problem_records_problem ON problem_records(problem_id);
`,
}

// LocalOnlyTables are user-private tables that a snapshot build must drop.
var LocalOnlyTables = []string{"watchlist", "notes", "prefs", "feedback", "llm_cache"}
