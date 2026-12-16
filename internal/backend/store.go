package backend

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"

	_ "modernc.org/sqlite"
)

var (
	ErrUserExists      = errors.New("username already exists")
	ErrUserNotFound    = errors.New("user not found")
	ErrLibraryExists   = errors.New("manga already in library")
	ErrLibraryNotFound = errors.New("library entry not found")
)

const backendSchema = `
PRAGMA foreign_keys = ON;
PRAGMA busy_timeout = 5000;

CREATE TABLE IF NOT EXISTS users (
	id            INTEGER PRIMARY KEY AUTOINCREMENT,
	username      TEXT NOT NULL UNIQUE,
	password_hash TEXT NOT NULL,
	created_at    TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%SZ', 'now'))
);

CREATE TABLE IF NOT EXISTS user_library (
	id              INTEGER PRIMARY KEY AUTOINCREMENT,
	user_id         INTEGER NOT NULL,
	manga_id        TEXT NOT NULL,
	status          TEXT NOT NULL DEFAULT 'plan-to-read'
	                CHECK (status IN ('plan-to-read', 'reading', 'completed')),
	current_chapter INTEGER NOT NULL DEFAULT 0 CHECK (current_chapter >= 0),
	updated_at      TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%SZ', 'now')),
	version         INTEGER NOT NULL DEFAULT 1 CHECK (version >= 1),
	UNIQUE (user_id, manga_id),
	FOREIGN KEY (user_id) REFERENCES users(id) ON DELETE CASCADE
);

CREATE INDEX IF NOT EXISTS idx_user_library_user_id ON user_library(user_id);
CREATE INDEX IF NOT EXISTS idx_user_library_manga_id ON user_library(manga_id);
`

type User struct {
	ID           int64
	Username     string
	PasswordHash string
	CreatedAt    string
}

type LibraryEntry struct {
	UserID         int64
	MangaID        string
	Status         string
	CurrentChapter int
	UpdatedAt      string
	Version        int64
}

type Store struct {
	db *sql.DB
}

func OpenStore(dbPath string) (*Store, error) {
	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		return nil, fmt.Errorf("open backend sqlite: %w", err)
	}
	db.SetMaxOpenConns(1)

	if err := db.Ping(); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("ping backend sqlite: %w", err)
	}
	if _, err := db.Exec(backendSchema); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("init backend schema: %w", err)
	}

	return &Store{db: db}, nil
}

func (s *Store) Close() error {
	return s.db.Close()
}

func (s *Store) CreateUser(ctx context.Context, username, passwordHash string) (User, error) {
	res, err := s.db.ExecContext(ctx, `
		INSERT INTO users (username, password_hash)
		VALUES (?, ?)
	`, username, passwordHash)
	if err != nil {
		if isUniqueConstraintErr(err) {
			return User{}, ErrUserExists
		}
		return User{}, err
	}

	id, err := res.LastInsertId()
	if err != nil {
		return User{}, err
	}
	return s.GetUserByID(ctx, id)
}

func (s *Store) GetUserByUsername(ctx context.Context, username string) (User, error) {
	var u User
	err := s.db.QueryRowContext(ctx, `
		SELECT id, username, password_hash, created_at
		FROM users
		WHERE username = ?
	`, username).Scan(&u.ID, &u.Username, &u.PasswordHash, &u.CreatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return User{}, ErrUserNotFound
	}
	if err != nil {
		return User{}, err
	}
	return u, nil
}

func (s *Store) GetUserByID(ctx context.Context, id int64) (User, error) {
	var u User
	err := s.db.QueryRowContext(ctx, `
		SELECT id, username, password_hash, created_at
		FROM users
		WHERE id = ?
	`, id).Scan(&u.ID, &u.Username, &u.PasswordHash, &u.CreatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return User{}, ErrUserNotFound
	}
	if err != nil {
		return User{}, err
	}
	return u, nil
}

func (s *Store) ListLibrary(ctx context.Context, userID int64) ([]LibraryEntry, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT user_id, manga_id, status, current_chapter, updated_at, version
		FROM user_library
		WHERE user_id = ?
		ORDER BY updated_at DESC, manga_id ASC
	`, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	entries := make([]LibraryEntry, 0)
	for rows.Next() {
		var e LibraryEntry
		if err := rows.Scan(&e.UserID, &e.MangaID, &e.Status, &e.CurrentChapter, &e.UpdatedAt, &e.Version); err != nil {
			return nil, err
		}
		entries = append(entries, e)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return entries, nil
}

func (s *Store) AddToLibrary(ctx context.Context, userID int64, mangaID, status string) (LibraryEntry, error) {
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO user_library (user_id, manga_id, status)
		VALUES (?, ?, ?)
	`, userID, mangaID, status)
	if err != nil {
		if isUniqueConstraintErr(err) {
			return LibraryEntry{}, ErrLibraryExists
		}
		return LibraryEntry{}, err
	}

	return s.GetLibraryEntry(ctx, userID, mangaID)
}

func (s *Store) GetLibraryEntry(ctx context.Context, userID int64, mangaID string) (LibraryEntry, error) {
	var e LibraryEntry
	err := s.db.QueryRowContext(ctx, `
		SELECT user_id, manga_id, status, current_chapter, updated_at, version
		FROM user_library
		WHERE user_id = ? AND manga_id = ?
	`, userID, mangaID).Scan(&e.UserID, &e.MangaID, &e.Status, &e.CurrentChapter, &e.UpdatedAt, &e.Version)
	if errors.Is(err, sql.ErrNoRows) {
		return LibraryEntry{}, ErrLibraryNotFound
	}
	if err != nil {
		return LibraryEntry{}, err
	}
	return e, nil
}

func (s *Store) UpdateProgress(ctx context.Context, userID int64, mangaID, status string, currentChapter int) (LibraryEntry, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return LibraryEntry{}, err
	}
	defer func() { _ = tx.Rollback() }()

	res, err := tx.ExecContext(ctx, `
		UPDATE user_library
		SET status = ?,
		    current_chapter = ?,
		    updated_at = strftime('%Y-%m-%dT%H:%M:%SZ', 'now'),
		    version = version + 1
		WHERE user_id = ? AND manga_id = ?
	`, status, currentChapter, userID, mangaID)
	if err != nil {
		return LibraryEntry{}, err
	}

	affected, err := res.RowsAffected()
	if err != nil {
		return LibraryEntry{}, err
	}
	if affected == 0 {
		return LibraryEntry{}, ErrLibraryNotFound
	}

	var updated LibraryEntry
	err = tx.QueryRowContext(ctx, `
		SELECT user_id, manga_id, status, current_chapter, updated_at, version
		FROM user_library
		WHERE user_id = ? AND manga_id = ?
	`, userID, mangaID).Scan(
		&updated.UserID,
		&updated.MangaID,
		&updated.Status,
		&updated.CurrentChapter,
		&updated.UpdatedAt,
		&updated.Version,
	)
	if err != nil {
		return LibraryEntry{}, err
	}

	if err := tx.Commit(); err != nil {
		return LibraryEntry{}, err
	}
	return updated, nil
}

func isUniqueConstraintErr(err error) bool {
	if err == nil {
		return false
	}
	msg := err.Error()
	return strings.Contains(msg, "UNIQUE constraint failed") || strings.Contains(msg, "constraint failed")
}
