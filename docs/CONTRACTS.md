# MangaHub Technical Contracts (Group 03)

**Course:** IT096IIU — Net-Centric Programming (International University)  
**Repository:** `NET-CENTRIC-GROUP03_PROJECT`  
**Go Module:** `mangahub`

This document locks the shared interfaces, message framing, status codes, and database ownership boundaries across `cmd/catalog`, `cmd/backend`, and `cmd/tui` so both team members can develop in parallel without integration mismatches.

---

## 1. Process Boundaries & Data Ownership

| Database File | Owner Process | Tables & Minimum Columns | Constraints & Rules |
| :--- | :--- | :--- | :--- |
| `catalog.db` | `cmd/catalog` (gRPC) | `manga(id, title, author, genres, status, total_chapters, description)` | Primary key `id`; `status IN ('ongoing','completed','hiatus')`; `total_chapters >= 0`; auto-seeded once on startup from `data/manga_seed.json` only when empty (>= 30 manga, >= 4 genres). |
| `backend.db` | `cmd/backend` (Gin) | `users(id, username, password_hash, created_at)` | `username` is `UNIQUE NOT NULL`; store bcrypt-hashed passwords only; never return `password_hash` in API responses. |
| `backend.db` | `cmd/backend` (Gin) | `user_library(id, user_id, manga_id, status, current_chapter, updated_at, version)` | `UNIQUE(user_id, manga_id)`; `status IN ('plan-to-read','reading','completed')`; `0 <= current_chapter <= total_chapters`; `version` monotonically increments server-side on every progress update. |

> **Strict Ownership Rule:** `cmd/backend` must **never** open `catalog.db` directly. Every catalog read or chapter count update must traverse gRPC to `cmd/catalog`.

---

## 2. HTTP REST Contract (`cmd/backend` — default `127.0.0.1:8080`)

- All responses use `Content-Type: application/json`.
- Protected routes require `Authorization: Bearer <jwt>`.
- The backend must always derive `user_id` from the verified JWT — never trust a client-supplied `user_id`.

### Endpoint Matrix

| Method | Path | Auth | Purpose | Status Codes |
| :--- | :--- | :--- | :--- | :--- |
| `GET` | `/api/health` | Public | Backend liveness check | `200` |
| `POST` | `/api/auth/register` | Public | Create a new user account | `201`, `400`, `409` |
| `POST` | `/api/auth/login` | Public | Verify credentials and issue JWT | `200`, `400`, `401` |
| `GET` | `/api/manga?q=...&genre=...` | Public / JWT | Search manga catalog via gRPC `SearchManga` | `200`, `503` |
| `GET` | `/api/manga/:id` | Public / JWT | Fetch manga details via gRPC `GetManga` (optional Redis cache-aside with `X-Cache: HIT\|MISS`) | `200`, `404`, `503` |
| `GET` | `/api/library` | JWT | List authenticated user's personal library | `200`, `401` |
| `POST` | `/api/library` | JWT | Add a manga to authenticated user's library | `201`, `400`, `401`, `404`, `409`, `503` |
| `PUT` | `/api/library/:mangaId/progress` | JWT | Validate & save `status` and `current_chapter`; increment `version`; push TCP event to same user's other active sessions | `200`, `400`, `401`, `403`, `404`, `503` |
| `POST` | `/api/admin/manga/:id/release` | `X-Admin-Key` | Update `total_chapters` via gRPC `UpdateChapters`, invalidate Redis cache (if enabled), broadcast UDP `new_chapter` alert | `200`, `400`, `401`, `403`, `404`, `503` |
| `GET` | `/ws` | JWT | Upgrade HTTP connection to WebSocket discussion hub | `101`, `401` |

### Standard Error Response

```json
{
  "error": "human-readable error message"
}
```

### HTTP Status Code Policy

- `400 Bad Request`: invalid JSON, missing required fields, invalid `status`, or `current_chapter < 0` / `current_chapter > total_chapters`.
- `401 Unauthorized`: missing, malformed, or expired JWT; invalid login credentials.
- `403 Forbidden`: valid token/request attempting an unauthorized action (e.g., invalid `X-Admin-Key` or cross-user access).
- `404 Not Found`: unknown manga ID or library entry.
- `409 Conflict`: duplicate username registration or duplicate `(user_id, manga_id)` library entry.
- `503 Service Unavailable`: gRPC Catalog Service is unreachable or timed out.

---

## 3. gRPC Catalog Contract (`proto/catalog.proto` — default `127.0.0.1:9092`)

- **Package:** `catalog`
- **Go Package Option:** `option go_package = "mangahub/gen/catalogpb";`
- **Required Unary RPCs:**
  1. `SearchManga(SearchMangaRequest) returns (SearchMangaResponse)`
  2. `GetManga(GetMangaRequest) returns (GetMangaResponse)`
  3. `UpdateChapters(UpdateChaptersRequest) returns (UpdateChaptersResponse)`
- **Deadlines & Error Mapping:**
  - `cmd/backend` must create a fresh `context.WithTimeout` (default `2000ms` via `GRPC_TIMEOUT_MS`) for every RPC call.
  - `codes.NotFound` -> HTTP `404`
  - `codes.InvalidArgument` -> HTTP `400`
  - `codes.Unavailable` / `codes.DeadlineExceeded` -> HTTP `503`

---

## 4. TCP Progress Sync Contract (`cmd/backend` — default `127.0.0.1:9090`)

- **Framing:** NDJSON — strictly **one JSON object terminated by `\n`** per message.
- **Session Handshake (Client -> Server, mandatory first message):**
  ```json
  {"type":"auth","token":"<jwt>"}
  ```
- **Auth Acknowledgment (Server -> Client):**
  ```json
  {"type":"auth_ok","user_id":1}
  ```
- **Auth Failure (Server -> Client, then close connection):**
  ```json
  {"type":"auth_error","error":"invalid or expired token"}
  ```
- **Progress Push Event (Server -> Other active TCP sessions of the same `user_id` only):**
  ```json
  {"type":"progress_updated","manga_id":"one-piece","status":"reading","chapter":25,"version":2}
  ```
- **Isolation Rule:** User C must never receive User A's `progress_updated` events.

---

## 5. UDP New-Chapter Alerts Contract (`cmd/backend` — default `127.0.0.1:9091`)

- **Framing:** One JSON object per UDP datagram (best-effort delivery; no guaranteed delivery claimed).
- **Subscribe (Client -> Server):**
  ```json
  {"type":"subscribe","token":"<jwt>"}
  ```
- **Unsubscribe (Client -> Server):**
  ```json
  {"type":"unsubscribe","token":"<jwt>"}
  ```
- **Optional Ack (Server -> Client):**
  ```json
  {"type":"ack","message":"subscribed"}
  ```
- **Chapter Release Broadcast (Server -> All subscribed client UDP addresses):**
  ```json
  {"type":"new_chapter","manga_id":"one-piece","title":"One Piece","chapter":1135}
  ```
- **Resilience Rule:** An unreachable, closed, or timed-out UDP receiver must never crash the backend server.

---

## 6. WebSocket Live Discussion Contract (`GET /ws` — default `127.0.0.1:8080`)

- **Authentication:** Pass JWT via `Authorization: Bearer <jwt>` header (or `?token=<jwt>` query parameter during WebSocket dial).
- **Join Room (Client -> Server):**
  ```json
  {"type":"join","room":"general"}
  ```
- **Leave Room (Client -> Server):**
  ```json
  {"type":"leave","room":"general"}
  ```
- **Chat Message (Client -> Server & Server -> Members of the same room):**
  ```json
  {"type":"chat","room":"general","sender":"alice","text":"Chapter 1135 is out!","timestamp":"2026-12-16T12:00:00Z"}
  ```
- **Room Isolation & Cleanup:** Server enforces room membership; messages sent in room `X` must never be delivered to clients in room `Y`. Disconnected clients must be unregistered cleanly from the Hub without disrupting remaining clients.

---

## 7. Optional Redis Cache-Aside Contract (F07 — default `127.0.0.1:6379`)

- **Scope:** Cache the response of `GET /api/manga/:id` when `REDIS_ENABLED=true`.
- **Key Format:** `mangahub:manga:<id>`
- **TTL:** `30` seconds (configurable via `REDIS_TTL_SECONDS`).
- **Observability Header:** Expose `X-Cache: HIT` or `X-Cache: MISS` on `GET /api/manga/:id`.
- **Invalidation:** Delete `mangahub:manga:<id>` immediately after `UpdateChapters` succeeds in `POST /api/admin/manga/:id/release`.
- **Graceful Fallback:** If Redis is unavailable, log the warning and fall back transparently to the gRPC Catalog Service (`catalog.db` remains the source of truth).

---

## 8. Required TUI Screens & Thread-Safety Rule (`cmd/tui`)

Required `tview` screens:
1. **Login / Register**
2. **Manga Browser** -> **Manga Details** -> **Add to Library**
3. **My Library** -> **Update Chapter**
4. **Discussion** (Select Room / Send / Receive)
5. **Notifications** (Incoming UDP alerts)
6. **Connection Status / Help**

> **Concurrency Rule:** Background goroutines listening on TCP, UDP, or WebSocket connections must **never** mutate `tview` widgets directly. All UI updates must be dispatched safely through `app.QueueUpdateDraw(...)`.