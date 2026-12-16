package backend

import (
	"errors"
	"log"
	"net/http"
	"strings"

	"mangahub/internal/protocol"

	"github.com/gin-gonic/gin"
)

type Server struct {
	store       *Store
	auth        *AuthService
	catalog     CatalogClient
	adminAPIKey string

	// Hooks populated in Milestone 4 for TCP progress sync and UDP chapter alerts.
	OnProgressUpdated func(userID int64, excludeSessionID string, entry protocol.LibraryEntryDTO)
	OnChapterReleased func(manga protocol.MangaDTO)
	WSHandler         gin.HandlerFunc
}

func NewServer(store *Store, auth *AuthService, catalog CatalogClient, adminAPIKey string) *Server {
	return &Server{
		store:       store,
		auth:        auth,
		catalog:     catalog,
		adminAPIKey: adminAPIKey,
	}
}

func (s *Server) NewRouter() *gin.Engine {
	r := gin.New()
	r.Use(gin.Logger(), gin.Recovery())

	api := r.Group("/api")
	{
		api.GET("/health", s.handleHealth)

		// F01 — Accounts and login
		api.POST("/auth/register", s.handleRegister)
		api.POST("/auth/login", s.handleLogin)

		// F02 — Manga discovery and details (via gRPC Catalog Service)
		api.GET("/manga", s.handleSearchManga)
		api.GET("/manga/:id", s.handleGetManga)

		// F03 — Personal library and reading progress (JWT protected)
		lib := api.Group("/library", s.auth.AuthMiddleware())
		{
			lib.GET("", s.handleListLibrary)
			lib.POST("", s.handleAddToLibrary)
			lib.PUT("/:mangaId/progress", s.handleUpdateProgress)
		}

		// F04 — Admin/demo chapter release trigger (gRPC update -> UDP broadcast hook)
		api.POST("/admin/manga/:id/release", s.handleAdminRelease)
	}

	// F05 — WebSocket upgrade route (wired in Milestone 4)
	if s.WSHandler != nil {
		r.GET("/ws", s.WSHandler)
	}

	return r
}

func (s *Server) handleHealth(c *gin.Context) {
	c.JSON(http.StatusOK, gin.H{"status": "ok"})
}

func (s *Server) handleRegister(c *gin.Context) {
	var req protocol.AuthRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, protocol.ErrorResponse{Error: "invalid JSON payload"})
		return
	}

	username := strings.TrimSpace(req.Username)
	password := req.Password
	if len(username) < 3 || len(username) > 32 {
		c.JSON(http.StatusBadRequest, protocol.ErrorResponse{Error: "username must be between 3 and 32 characters"})
		return
	}
	if len(password) < 6 {
		c.JSON(http.StatusBadRequest, protocol.ErrorResponse{Error: "password must be at least 6 characters"})
		return
	}

	hash, err := HashPassword(password)
	if err != nil {
		log.Printf("[backend] bcrypt error: %v", err)
		c.JSON(http.StatusInternalServerError, protocol.ErrorResponse{Error: "internal server error"})
		return
	}

	user, err := s.store.CreateUser(c.Request.Context(), username, hash)
	if errors.Is(err, ErrUserExists) {
		c.JSON(http.StatusConflict, protocol.ErrorResponse{Error: "username already exists"})
		return
	}
	if err != nil {
		log.Printf("[backend] create user error: %v", err)
		c.JSON(http.StatusInternalServerError, protocol.ErrorResponse{Error: "internal server error"})
		return
	}

	token, err := s.auth.GenerateToken(user.ID, user.Username)
	if err != nil {
		log.Printf("[backend] generate token error: %v", err)
		c.JSON(http.StatusInternalServerError, protocol.ErrorResponse{Error: "internal server error"})
		return
	}

	c.JSON(http.StatusCreated, protocol.AuthResponse{
		Token:    token,
		UserID:   user.ID,
		Username: user.Username,
	})
}

func (s *Server) handleLogin(c *gin.Context) {
	var req protocol.AuthRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, protocol.ErrorResponse{Error: "invalid JSON payload"})
		return
	}

	username := strings.TrimSpace(req.Username)
	if username == "" || req.Password == "" {
		c.JSON(http.StatusBadRequest, protocol.ErrorResponse{Error: "username and password are required"})
		return
	}

	user, err := s.store.GetUserByUsername(c.Request.Context(), username)
	if errors.Is(err, ErrUserNotFound) || (err == nil && !CheckPassword(user.PasswordHash, req.Password)) {
		c.JSON(http.StatusUnauthorized, protocol.ErrorResponse{Error: "invalid username or password"})
		return
	}
	if err != nil {
		log.Printf("[backend] login query error: %v", err)
		c.JSON(http.StatusInternalServerError, protocol.ErrorResponse{Error: "internal server error"})
		return
	}

	token, err := s.auth.GenerateToken(user.ID, user.Username)
	if err != nil {
		log.Printf("[backend] generate token error: %v", err)
		c.JSON(http.StatusInternalServerError, protocol.ErrorResponse{Error: "internal server error"})
		return
	}

	c.JSON(http.StatusOK, protocol.AuthResponse{
		Token:    token,
		UserID:   user.ID,
		Username: user.Username,
	})
}

func (s *Server) handleSearchManga(c *gin.Context) {
	q := strings.TrimSpace(c.Query("q"))
	genre := strings.TrimSpace(c.Query("genre"))

	items, err := s.catalog.SearchManga(c.Request.Context(), q, genre)
	if err != nil {
		code, msg := MapGRPCError(err)
		c.JSON(code, protocol.ErrorResponse{Error: msg})
		return
	}

	c.JSON(http.StatusOK, protocol.MangaSearchResponse{
		Manga: items,
		Total: len(items),
	})
}

func (s *Server) handleGetManga(c *gin.Context) {
	id := strings.TrimSpace(c.Param("id"))
	if id == "" {
		c.JSON(http.StatusBadRequest, protocol.ErrorResponse{Error: "manga id is required"})
		return
	}

	manga, err := s.catalog.GetManga(c.Request.Context(), id)
	if err != nil {
		code, msg := MapGRPCError(err)
		c.JSON(code, protocol.ErrorResponse{Error: msg})
		return
	}

	c.JSON(http.StatusOK, manga)
}

func (s *Server) handleListLibrary(c *gin.Context) {
	userID, _, ok := currentUser(c)
	if !ok {
		c.JSON(http.StatusUnauthorized, protocol.ErrorResponse{Error: "unauthenticated"})
		return
	}

	entries, err := s.store.ListLibrary(c.Request.Context(), userID)
	if err != nil {
		log.Printf("[backend] list library error: %v", err)
		c.JSON(http.StatusInternalServerError, protocol.ErrorResponse{Error: "internal server error"})
		return
	}

	dtos := make([]protocol.LibraryEntryDTO, 0, len(entries))
	for _, e := range entries {
		dto := toLibraryDTO(e, "", 0)
		// Best-effort metadata enrichment from Catalog Service without failing the user's library read.
		if manga, err := s.catalog.GetManga(c.Request.Context(), e.MangaID); err == nil {
			dto.Title = manga.Title
			dto.TotalChapters = manga.TotalChapters
		}
		dtos = append(dtos, dto)
	}

	c.JSON(http.StatusOK, dtos)
}

func (s *Server) handleAddToLibrary(c *gin.Context) {
	userID, _, ok := currentUser(c)
	if !ok {
		c.JSON(http.StatusUnauthorized, protocol.ErrorResponse{Error: "unauthenticated"})
		return
	}

	var req protocol.AddLibraryRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, protocol.ErrorResponse{Error: "invalid JSON payload"})
		return
	}

	mangaID := strings.TrimSpace(req.MangaID)
	if mangaID == "" {
		c.JSON(http.StatusBadRequest, protocol.ErrorResponse{Error: "manga_id is required"})
		return
	}

	statusStr := strings.TrimSpace(req.Status)
	if statusStr == "" {
		statusStr = "plan-to-read"
	}
	if !isValidLibraryStatus(statusStr) {
		c.JSON(http.StatusBadRequest, protocol.ErrorResponse{Error: "status must be plan-to-read, reading, or completed"})
		return
	}

	// Verify manga exists in the Catalog Service via gRPC
	manga, err := s.catalog.GetManga(c.Request.Context(), mangaID)
	if err != nil {
		code, msg := MapGRPCError(err)
		c.JSON(code, protocol.ErrorResponse{Error: msg})
		return
	}

	entry, err := s.store.AddToLibrary(c.Request.Context(), userID, manga.ID, statusStr)
	if errors.Is(err, ErrLibraryExists) {
		c.JSON(http.StatusConflict, protocol.ErrorResponse{Error: "manga already in your library"})
		return
	}
	if err != nil {
		log.Printf("[backend] add library error: %v", err)
		c.JSON(http.StatusInternalServerError, protocol.ErrorResponse{Error: "internal server error"})
		return
	}

	c.JSON(http.StatusCreated, toLibraryDTO(entry, manga.Title, manga.TotalChapters))
}

func (s *Server) handleUpdateProgress(c *gin.Context) {
	userID, _, ok := currentUser(c)
	if !ok {
		c.JSON(http.StatusUnauthorized, protocol.ErrorResponse{Error: "unauthenticated"})
		return
	}

	mangaID := strings.TrimSpace(c.Param("mangaId"))
	if mangaID == "" {
		c.JSON(http.StatusBadRequest, protocol.ErrorResponse{Error: "mangaId is required"})
		return
	}

	var req protocol.UpdateProgressRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, protocol.ErrorResponse{Error: "invalid JSON payload"})
		return
	}

	statusStr := strings.TrimSpace(req.Status)
	if !isValidLibraryStatus(statusStr) {
		c.JSON(http.StatusBadRequest, protocol.ErrorResponse{Error: "status must be plan-to-read, reading, or completed"})
		return
	}
	if req.CurrentChapter < 0 {
		c.JSON(http.StatusBadRequest, protocol.ErrorResponse{Error: "current_chapter must be >= 0"})
		return
	}

	// Validate chapter upper bound against authoritative Catalog Service
	manga, err := s.catalog.GetManga(c.Request.Context(), mangaID)
	if err != nil {
		code, msg := MapGRPCError(err)
		c.JSON(code, protocol.ErrorResponse{Error: msg})
		return
	}
	if req.CurrentChapter > int(manga.TotalChapters) {
		c.JSON(http.StatusBadRequest, protocol.ErrorResponse{
			Error: "current_chapter cannot exceed total_chapters",
		})
		return
	}

	updated, err := s.store.UpdateProgress(c.Request.Context(), userID, manga.ID, statusStr, req.CurrentChapter)
	if errors.Is(err, ErrLibraryNotFound) {
		c.JSON(http.StatusNotFound, protocol.ErrorResponse{Error: "manga not found in your library"})
		return
	}
	if err != nil {
		log.Printf("[backend] update progress error: %v", err)
		c.JSON(http.StatusInternalServerError, protocol.ErrorResponse{Error: "internal server error"})
		return
	}

	dto := toLibraryDTO(updated, manga.Title, manga.TotalChapters)
	if s.OnProgressUpdated != nil {
		s.OnProgressUpdated(userID, strings.TrimSpace(c.GetHeader("X-Session-ID")), dto)
	}

	c.JSON(http.StatusOK, dto)
}

func (s *Server) handleAdminRelease(c *gin.Context) {
	providedKey := strings.TrimSpace(c.GetHeader("X-Admin-Key"))
	if providedKey == "" {
		c.JSON(http.StatusUnauthorized, protocol.ErrorResponse{Error: "missing X-Admin-Key header"})
		return
	}
	if providedKey != s.adminAPIKey {
		c.JSON(http.StatusForbidden, protocol.ErrorResponse{Error: "invalid admin key"})
		return
	}

	mangaID := strings.TrimSpace(c.Param("id"))
	if mangaID == "" {
		c.JSON(http.StatusBadRequest, protocol.ErrorResponse{Error: "manga id is required"})
		return
	}

	var req protocol.ReleaseChapterRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, protocol.ErrorResponse{Error: "invalid JSON payload"})
		return
	}
	if req.TotalChapters <= 0 {
		c.JSON(http.StatusBadRequest, protocol.ErrorResponse{Error: "total_chapters must be greater than 0"})
		return
	}

	updated, err := s.catalog.UpdateChapters(c.Request.Context(), mangaID, req.TotalChapters)
	if err != nil {
		code, msg := MapGRPCError(err)
		c.JSON(code, protocol.ErrorResponse{Error: msg})
		return
	}

	if s.OnChapterReleased != nil {
		s.OnChapterReleased(updated)
	}

	c.JSON(http.StatusOK, updated)
}

func isValidLibraryStatus(status string) bool {
	switch status {
	case "plan-to-read", "reading", "completed":
		return true
	default:
		return false
	}
}

func toLibraryDTO(e LibraryEntry, title string, totalChapters int32) protocol.LibraryEntryDTO {
	return protocol.LibraryEntryDTO{
		UserID:         e.UserID,
		MangaID:        e.MangaID,
		Title:          title,
		TotalChapters:  totalChapters,
		Status:         e.Status,
		CurrentChapter: e.CurrentChapter,
		UpdatedAt:      e.UpdatedAt,
		Version:        e.Version,
	}
}
