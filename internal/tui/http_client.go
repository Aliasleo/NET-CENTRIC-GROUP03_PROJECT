package tui

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"mangahub/internal/protocol"
)

type HTTPClient struct {
	baseURL string
	client  *http.Client

	mu        sync.RWMutex
	token     string
	sessionID string
}

func NewHTTPClient(baseURL, sessionID string) *HTTPClient {
	return &HTTPClient{
		baseURL: strings.TrimRight(strings.TrimSpace(baseURL), "/"),
		client: &http.Client{
			Timeout: 5 * time.Second,
		},
		sessionID: sessionID,
	}
}

func (c *HTTPClient) SetToken(token string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.token = strings.TrimSpace(token)
}

func (c *HTTPClient) Token() string {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.token
}

func (c *HTTPClient) SessionID() string {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.sessionID
}

func (c *HTTPClient) Health(ctx context.Context) error {
	return c.doJSON(ctx, http.MethodGet, "/api/health", nil, nil, false)
}

func (c *HTTPClient) Register(ctx context.Context, username, password string) (protocol.AuthResponse, error) {
	var resp protocol.AuthResponse
	err := c.doJSON(ctx, http.MethodPost, "/api/auth/register", protocol.AuthRequest{
		Username: username,
		Password: password,
	}, &resp, false)
	if err == nil {
		c.SetToken(resp.Token)
	}
	return resp, err
}

func (c *HTTPClient) Login(ctx context.Context, username, password string) (protocol.AuthResponse, error) {
	var resp protocol.AuthResponse
	err := c.doJSON(ctx, http.MethodPost, "/api/auth/login", protocol.AuthRequest{
		Username: username,
		Password: password,
	}, &resp, false)
	if err == nil {
		c.SetToken(resp.Token)
	}
	return resp, err
}

func (c *HTTPClient) SearchManga(ctx context.Context, query, genre string) (protocol.MangaSearchResponse, error) {
	params := url.Values{}
	if q := strings.TrimSpace(query); q != "" {
		params.Set("q", q)
	}
	if g := strings.TrimSpace(genre); g != "" {
		params.Set("genre", g)
	}
	path := "/api/manga"
	if encoded := params.Encode(); encoded != "" {
		path += "?" + encoded
	}

	var resp protocol.MangaSearchResponse
	err := c.doJSON(ctx, http.MethodGet, path, nil, &resp, false)
	return resp, err
}

func (c *HTTPClient) GetManga(ctx context.Context, id string) (protocol.MangaDTO, error) {
	var resp protocol.MangaDTO
	err := c.doJSON(ctx, http.MethodGet, "/api/manga/"+url.PathEscape(id), nil, &resp, false)
	return resp, err
}

func (c *HTTPClient) ListLibrary(ctx context.Context) ([]protocol.LibraryEntryDTO, error) {
	var resp []protocol.LibraryEntryDTO
	err := c.doJSON(ctx, http.MethodGet, "/api/library", nil, &resp, true)
	return resp, err
}

func (c *HTTPClient) AddToLibrary(ctx context.Context, mangaID, status string) (protocol.LibraryEntryDTO, error) {
	var resp protocol.LibraryEntryDTO
	err := c.doJSON(ctx, http.MethodPost, "/api/library", protocol.AddLibraryRequest{
		MangaID: mangaID,
		Status:  status,
	}, &resp, true)
	return resp, err
}

func (c *HTTPClient) UpdateProgress(ctx context.Context, mangaID, status string, chapter int) (protocol.LibraryEntryDTO, error) {
	var resp protocol.LibraryEntryDTO
	err := c.doJSON(ctx, http.MethodPut, "/api/library/"+url.PathEscape(mangaID)+"/progress", protocol.UpdateProgressRequest{
		Status:         status,
		CurrentChapter: chapter,
	}, &resp, true)
	return resp, err
}

func (c *HTTPClient) doJSON(ctx context.Context, method, path string, reqBody, respOut any, withAuth bool) error {
	var bodyReader io.Reader
	if reqBody != nil {
		raw, err := json.Marshal(reqBody)
		if err != nil {
			return fmt.Errorf("encode request: %w", err)
		}
		bodyReader = bytes.NewReader(raw)
	}

	req, err := http.NewRequestWithContext(ctx, method, c.baseURL+path, bodyReader)
	if err != nil {
		return fmt.Errorf("build request: %w", err)
	}
	if reqBody != nil {
		req.Header.Set("Content-Type", "application/json")
	}

	c.mu.RLock()
	token := c.token
	sessionID := c.sessionID
	c.mu.RUnlock()

	if withAuth && token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	if sessionID != "" {
		req.Header.Set("X-Session-ID", sessionID)
	}

	resp, err := c.client.Do(req)
	if err != nil {
		return fmt.Errorf("backend unreachable: %w", err)
	}
	defer resp.Body.Close()

	data, err := io.ReadAll(resp.Body)
	if err != nil {
		return fmt.Errorf("read response: %w", err)
	}

	if resp.StatusCode >= 400 {
		var errResp protocol.ErrorResponse
		if json.Unmarshal(data, &errResp) == nil && strings.TrimSpace(errResp.Error) != "" {
			return fmt.Errorf("HTTP %d: %s", resp.StatusCode, errResp.Error)
		}
		return fmt.Errorf("HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(data)))
	}

	if respOut != nil && len(data) > 0 {
		if err := json.Unmarshal(data, respOut); err != nil {
			return fmt.Errorf("decode response: %w", err)
		}
	}
	return nil
}
