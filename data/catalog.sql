-- Owned exclusively by cmd/catalog (catalog.db)
PRAGMA foreign_keys = ON;

CREATE TABLE IF NOT EXISTS manga (
    id             TEXT PRIMARY KEY,
    title          TEXT NOT NULL,
    author         TEXT NOT NULL,
    genres         TEXT NOT NULL, -- JSON array of genre strings, e.g. ["Action","Adventure"]
    status         TEXT NOT NULL CHECK (status IN ('ongoing', 'completed', 'hiatus')),
    total_chapters INTEGER NOT NULL CHECK (total_chapters >= 0),
    description    TEXT NOT NULL
);

CREATE INDEX IF NOT EXISTS idx_manga_title ON manga(title);
CREATE INDEX IF NOT EXISTS idx_manga_author ON manga(author);