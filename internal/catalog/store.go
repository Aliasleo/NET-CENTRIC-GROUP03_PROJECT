package catalog

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"

	_ "modernc.org/sqlite"
)

var ErrNotFound = errors.New("manga not found")

const catalogSchema = `
PRAGMA foreign_keys = ON;
PRAGMA busy_timeout = 5000;

CREATE TABLE IF NOT EXISTS manga (
	id             TEXT PRIMARY KEY,
	title          TEXT NOT NULL,
	author         TEXT NOT NULL,
	genres         TEXT NOT NULL,
	status         TEXT NOT NULL CHECK (status IN ('ongoing', 'completed', 'hiatus')),
	total_chapters INTEGER NOT NULL CHECK (total_chapters >= 0),
	description    TEXT NOT NULL
);

CREATE INDEX IF NOT EXISTS idx_manga_title ON manga(title);
CREATE INDEX IF NOT EXISTS idx_manga_author ON manga(author);
`

type Manga struct {
	ID            string   `json:"id"`
	Title         string   `json:"title"`
	Author        string   `json:"author"`
	Genres        []string `json:"genres"`
	Status        string   `json:"status"`
	TotalChapters int32    `json:"total_chapters"`
	Description   string   `json:"description"`
}

type Store struct {
	db *sql.DB
}

func OpenStore(dbPath string) (*Store, error) {
	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		return nil, fmt.Errorf("open catalog sqlite: %w", err)
	}
	// Serialize writes through a single SQLite connection to avoid SQLITE_BUSY errors.
	db.SetMaxOpenConns(1)

	if err := db.Ping(); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("ping catalog sqlite: %w", err)
	}
	if _, err := db.Exec(catalogSchema); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("init catalog schema: %w", err)
	}

	return &Store{db: db}, nil
}

func (s *Store) Close() error {
	return s.db.Close()
}

// SeedIfEmpty imports records from seedPath only when the manga table is empty.
func (s *Store) SeedIfEmpty(ctx context.Context, seedPath string) (int, error) {
	var count int
	if err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM manga`).Scan(&count); err != nil {
		return 0, fmt.Errorf("count manga: %w", err)
	}
	if count > 0 || strings.TrimSpace(seedPath) == "" {
		return 0, nil
	}

	raw, err := os.ReadFile(seedPath)
	if err != nil {
		return 0, fmt.Errorf("read seed file %q: %w", seedPath, err)
	}

	var items []Manga
	if err := json.Unmarshal(raw, &items); err != nil {
		return 0, fmt.Errorf("parse seed file %q: %w", seedPath, err)
	}

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, fmt.Errorf("begin seed tx: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	stmt, err := tx.PrepareContext(ctx, `
		INSERT INTO manga (id, title, author, genres, status, total_chapters, description)
		VALUES (?, ?, ?, ?, ?, ?, ?)
	`)
	if err != nil {
		return 0, fmt.Errorf("prepare seed insert: %w", err)
	}
	defer stmt.Close()

	for _, m := range items {
		genresJSON, err := json.Marshal(m.Genres)
		if err != nil {
			return 0, fmt.Errorf("marshal genres for %q: %w", m.ID, err)
		}
		if _, err := stmt.ExecContext(ctx, m.ID, m.Title, m.Author, string(genresJSON), m.Status, m.TotalChapters, m.Description); err != nil {
			return 0, fmt.Errorf("insert seed manga %q: %w", m.ID, err)
		}
	}

	if err := tx.Commit(); err != nil {
		return 0, fmt.Errorf("commit seed tx: %w", err)
	}
	return len(items), nil
}

func (s *Store) Search(ctx context.Context, query, genre string) ([]Manga, error) {
	q := strings.TrimSpace(query)
	g := strings.ToLower(strings.TrimSpace(genre))

	rows, err := s.db.QueryContext(ctx, `
		SELECT id, title, author, genres, status, total_chapters, description
		FROM manga
		WHERE (? = '' OR LOWER(title) LIKE '%' || LOWER(?) || '%' OR LOWER(author) LIKE '%' || LOWER(?) || '%' OR LOWER(id) LIKE '%' || LOWER(?) || '%')
		ORDER BY title ASC, id ASC
	`, q, q, q, q)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	results := make([]Manga, 0)
	for rows.Next() {
		m, err := scanManga(rows)
		if err != nil {
			return nil, err
		}
		if g != "" && !hasGenre(m.Genres, g) {
			continue
		}
		results = append(results, m)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return results, nil
}

func (s *Store) GetByID(ctx context.Context, id string) (Manga, error) {
	row := s.db.QueryRowContext(ctx, `
		SELECT id, title, author, genres, status, total_chapters, description
		FROM manga
		WHERE id = ?
	`, id)

	m, err := scanManga(row)
	if errors.Is(err, sql.ErrNoRows) {
		return Manga{}, ErrNotFound
	}
	if err != nil {
		return Manga{}, err
	}
	return m, nil
}

func (s *Store) UpdateChapters(ctx context.Context, id string, totalChapters int32) (Manga, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return Manga{}, err
	}
	defer func() { _ = tx.Rollback() }()

	res, err := tx.ExecContext(ctx, `
		UPDATE manga
		SET total_chapters = ?
		WHERE id = ?
	`, totalChapters, id)
	if err != nil {
		return Manga{}, err
	}

	affected, err := res.RowsAffected()
	if err != nil {
		return Manga{}, err
	}
	if affected == 0 {
		return Manga{}, ErrNotFound
	}

	row := tx.QueryRowContext(ctx, `
		SELECT id, title, author, genres, status, total_chapters, description
		FROM manga
		WHERE id = ?
	`, id)
	updated, err := scanManga(row)
	if err != nil {
		return Manga{}, err
	}

	if err := tx.Commit(); err != nil {
		return Manga{}, err
	}
	return updated, nil
}

type scanner interface {
	Scan(dest ...any) error
}

func scanManga(sc scanner) (Manga, error) {
	var (
		m          Manga
		genresJSON string
	)
	if err := sc.Scan(&m.ID, &m.Title, &m.Author, &genresJSON, &m.Status, &m.TotalChapters, &m.Description); err != nil {
		return Manga{}, err
	}
	if err := json.Unmarshal([]byte(genresJSON), &m.Genres); err != nil {
		return Manga{}, fmt.Errorf("unmarshal genres for %q: %w", m.ID, err)
	}
	return m, nil
}

func hasGenre(genres []string, targetLower string) bool {
	for _, item := range genres {
		if strings.Contains(strings.ToLower(item), targetLower) {
			return true
		}
	}
	return false
}
