package protocol

import "time"

// ===== HTTP REST DTOs =====

type ErrorResponse struct {
	Error string `json:"error"`
}

type AuthRequest struct {
	Username string `json:"username"`
	Password string `json:"password"`
}

type AuthResponse struct {
	Token    string `json:"token"`
	UserID   int64  `json:"user_id"`
	Username string `json:"username"`
}

type MangaDTO struct {
	ID            string   `json:"id"`
	Title         string   `json:"title"`
	Author        string   `json:"author"`
	Genres        []string `json:"genres"`
	Status        string   `json:"status"`
	TotalChapters int32    `json:"total_chapters"`
	Description   string   `json:"description"`
}

type MangaSearchResponse struct {
	Manga []MangaDTO `json:"manga"`
	Total int        `json:"total"`
}

type AddLibraryRequest struct {
	MangaID string `json:"manga_id"`
	Status  string `json:"status,omitempty"` // default: "plan-to-read"
}

type UpdateProgressRequest struct {
	Status         string `json:"status"`
	CurrentChapter int    `json:"current_chapter"`
}

type LibraryEntryDTO struct {
	UserID         int64  `json:"user_id"`
	MangaID        string `json:"manga_id"`
	Title          string `json:"title,omitempty"`
	TotalChapters  int32  `json:"total_chapters,omitempty"`
	Status         string `json:"status"`
	CurrentChapter int    `json:"current_chapter"`
	UpdatedAt      string `json:"updated_at"`
	Version        int64  `json:"version"`
}

type ReleaseChapterRequest struct {
	TotalChapters int32 `json:"total_chapters"`
}

// ===== TCP Progress Sync Messages (NDJSON: 1 JSON object + '\n') =====

const (
	TCPTypeAuth            = "auth"
	TCPTypeAuthOK          = "auth_ok"
	TCPTypeAuthError       = "auth_error"
	TCPTypeProgressUpdated = "progress_updated"
)

type TCPMessage struct {
	Type      string `json:"type"`
	Token     string `json:"token,omitempty"`
	SessionID string `json:"session_id,omitempty"`
	UserID    int64  `json:"user_id,omitempty"`
	MangaID   string `json:"manga_id,omitempty"`
	Status    string `json:"status,omitempty"`
	Chapter   int    `json:"chapter,omitempty"`
	Version   int64  `json:"version,omitempty"`
	Error     string `json:"error,omitempty"`
}

// ===== UDP New-Chapter Notification Datagrams =====

const (
	UDPTypeSubscribe   = "subscribe"
	UDPTypeUnsubscribe = "unsubscribe"
	UDPTypeAck         = "ack"
	UDPTypeNewChapter  = "new_chapter"
)

type UDPMessage struct {
	Type    string `json:"type"`
	Token   string `json:"token,omitempty"`
	MangaID string `json:"manga_id,omitempty"`
	Title   string `json:"title,omitempty"`
	Chapter int32  `json:"chapter,omitempty"`
	Message string `json:"message,omitempty"`
}

// ===== WebSocket Live Discussion Messages =====

const (
	WSTypeJoin   = "join"
	WSTypeLeave  = "leave"
	WSTypeChat   = "chat"
	WSTypeSystem = "system"
	WSTypeError  = "error"
)

type WSMessage struct {
	Type      string    `json:"type"`
	Room      string    `json:"room"`
	Sender    string    `json:"sender,omitempty"`
	Text      string    `json:"text,omitempty"`
	Timestamp time.Time `json:"timestamp,omitempty"`
}
