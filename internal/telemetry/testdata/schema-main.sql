
CREATE TABLE IF NOT EXISTS export(
  seq    INTEGER PRIMARY KEY AUTOINCREMENT,
  at     INTEGER NOT NULL,
  path   TEXT NOT NULL,
  signal TEXT NOT NULL,
  bytes  INTEGER NOT NULL,
  body   TEXT NOT NULL) STRICT;
CREATE INDEX IF NOT EXISTS export_path ON export(path, seq, signal);
CREATE TABLE IF NOT EXISTS model_call(
  seq         INTEGER NOT NULL,
  at          INTEGER NOT NULL,
  path        TEXT NOT NULL,
  model       TEXT NOT NULL,
  input       INTEGER,
  output      INTEGER,
  cache_read  INTEGER,
  cache_write INTEGER,
  trace_id    TEXT NOT NULL) STRICT;
CREATE INDEX IF NOT EXISTS model_call_sum ON model_call(path, model, at, seq, input, output, cache_read, cache_write);
CREATE INDEX IF NOT EXISTS model_call_seq ON model_call(seq);
CREATE TABLE IF NOT EXISTS span(
  id       INTEGER PRIMARY KEY AUTOINCREMENT,
  seq      INTEGER NOT NULL,
  path     TEXT NOT NULL,
  speaker  TEXT NOT NULL,
  trace_id TEXT NOT NULL,
  span_id  TEXT NOT NULL,
  parent   TEXT NOT NULL,
  name     TEXT NOT NULL,
  start    INTEGER NOT NULL,
  duration INTEGER NOT NULL,
  failed   INTEGER NOT NULL,
  trace_by TEXT NOT NULL,
  links    TEXT NOT NULL,
  -- facts holds the facts of a span of the system, in the form of factsText.
  -- For its span of a task's life, named otlp.TaskSpanName, which has no
  -- facts, it holds the label and the realm name as the two pairs label=...
  -- and realm_name=..., in this order, each when present. A row of a build
  -- before the two members holds the empty text there.
  facts    TEXT NOT NULL,
  open     INTEGER NOT NULL) STRICT;
CREATE UNIQUE INDEX IF NOT EXISTS span_trace ON span(trace_id, span_id, path, speaker);
CREATE INDEX IF NOT EXISTS span_order ON span(trace_id, start, id, path);
CREATE INDEX IF NOT EXISTS span_seq ON span(seq);
CREATE TABLE IF NOT EXISTS arrival(
  seq   INTEGER PRIMARY KEY,
  at    INTEGER NOT NULL,
  bytes INTEGER NOT NULL) STRICT;
CREATE TABLE IF NOT EXISTS rows_gone(
  one INTEGER PRIMARY KEY CHECK (one = 1),
  at  INTEGER NOT NULL) STRICT;
CREATE TABLE IF NOT EXISTS gone(
  path TEXT PRIMARY KEY,
  upto INTEGER NOT NULL) STRICT, WITHOUT ROWID;
