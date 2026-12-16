# MangaHub — Network-Centric Programming Project (Group 03)

**Course:** IT096IIU — Net-Centric Programming (International University)  
**Assessment:** Group Project (Midterm Replacement — 30%)  
**Repository:** `NET-CENTRIC-GROUP03_PROJECT` | **Submission Archive:** `Group03_MangaHub.zip`  
**Go Module:** `mangahub` (Go 1.25+)

MangaHub is a multi-protocol manga discovery, reading-progress tracking, notification, and live-discussion system built in Go. It consists of **three independently runnable Go processes**: a gRPC Catalog Service, a Go/Gin Backend (HTTP REST, TCP progress hub, UDP chapter announcer, and WebSocket chat hub), and a `tview` Terminal User Interface (TUI) client.

---

## 1. Team Members & Ownership

| Member | Student ID | Role | Primary Responsibilities |
| :--- | :--- | :--- | :--- |
| **Nguyễn Minh Đức** | `ITCSIU24021` | Project Owner | Repository & contracts setup, `.proto` & gRPC Catalog Service (`cmd/catalog`), SQLite schemas & seed data, Backend Auth/Library & TCP Progress Sync, Technical Report integration |
| **Trần Đức Phong** | `ITITIU22123` | Core Collaborator | Go `tview` TUI client (`cmd/tui`), UDP New-Chapter Notifications, WebSocket Live Discussion Hub, multi-client & failure-mode testing, optional Redis cache verification |

> Both members co-own end-to-end integration, automated testing (`go test ./...`), live demonstration, and technical Q&A.

---

## 2. System Architecture & Protocol Mapping

```text
┌────────────────────────────────────────┐
│        MangaHub TUI Client (Go)        │
│    Search | Library | Chat | Alerts    │
└───────┬──────────┬──────────┬──────────┘
        │          │          │
HTTP/JSON ─────────┤          ├──── WebSocket (:8080/ws) : Live room chat
TCP (:9090) ───────┤          │
UDP (:9091) ───────┘          │
                              ▼
┌────────────────────────────────────────┐
│       MangaHub Backend (Go + Gin)      │
│  REST API | TCP Hub | UDP | WS Hub     │
│  Storage: backend.db (users, library)  │
└───────────────────┬────────────────────┘
                    │ gRPC / Protobuf (:9092, bounded deadline)
                    │ (Optional F07: Redis cache-aside :6379)
                    ▼
┌────────────────────────────────────────┐
│      Manga Catalog Service (Go)        │
│  gRPC Server (Search, Get, Update)     │
│  Storage: catalog.db (manga catalog)   │
└────────────────────────────────────────┘
```

| Protocol / Tech | Library / Stack | Real MangaHub Feature |
| :--- | :--- | :--- |
| **HTTP REST** | Go + Gin (`github.com/gin-gonic/gin`) | User register/login (JWT), manga search/details, personal library CRUD, reading progress updates |
| **TCP** | Go `net` (NDJSON `\n` framing) | Real-time reading-progress sync pushed across concurrent TUI sessions of the same user |
| **UDP** | Go `net` (JSON datagrams) | Best-effort new-chapter release notifications pushed to subscribed TUI clients |
| **WebSocket** | Gorilla WebSocket (`github.com/gorilla/websocket`) | Full-duplex live room discussion with server-enforced room isolation & disconnect cleanup |
| **gRPC** | `google.golang.org/grpc` + Protobuf | Server-to-server RPC (`SearchManga`, `GetManga`, `UpdateChapters`) from Gin Backend to separate Catalog Service |
| **TUI Client** | `github.com/rivo/tview` | Keyboard-driven interactive terminal UI with thread-safe `QueueUpdateDraw` updates |
| **Persistence** | SQLite + Go `database/sql` (`modernc.org/sqlite`) | Separate SQLite files: `backend.db` (`users`, `user_library`) and `catalog.db` (`manga`) |
| **Redis (Optional)** | `github.com/redis/go-redis/v9` | Cache-aside for `GET /api/manga/:id` (`TTL=30s`, `X-Cache: HIT\|MISS`, invalidation on chapter release) |

---

## 3. Repository Structure

```text
NET-CENTRIC-GROUP03_PROJECT/
├── cmd/
│   ├── catalog/             # Process 1: Standalone gRPC Catalog Service
│   ├── backend/             # Process 2: Gin HTTP + TCP + UDP + WebSocket Backend
│   └── tui/                 # Process 3: Go tview TUI Client
├── proto/
│   └── catalog.proto        # gRPC service & message contract
├── gen/
│   └── catalogpb/           # Generated Go protobuf & gRPC stubs (committed)
├── internal/
│   ├── config/              # Environment variable & .env configuration loader
│   ├── protocol/            # Shared JSON payloads for HTTP, TCP, UDP, WebSocket
│   ├── catalog/             # Catalog SQLite repo & gRPC server handlers
│   ├── backend/             # Gin handlers, JWT auth, SQLite store, TCP/UDP/WS hubs, gRPC client
│   └── tui/                 # tview screens & concurrent network clients
├── data/
│   ├── catalog.sql          # SQLite schema for catalog.db
│   ├── backend.sql          # SQLite schema for backend.db
│   └── manga_seed.json      # 30+ manga records across 6+ genres (seeded when empty)
├── docs/
│   └── CONTRACTS.md         # Frozen API, framing, status code & schema contracts
├── scripts/
│   ├── gen.ps1              # Windows PowerShell script to regenerate gRPC stubs
│   └── gen.sh               # Bash script to regenerate gRPC stubs
├── .env.example             # Sample configuration template (no real secrets)
├── .gitignore
├── go.mod
├── go.sum
└── README.md
```

---

## 4. Prerequisites & Local Setup

### Prerequisites
- **Go:** `1.25` or later (`go version`)
- **Protocol Buffers Compiler (`protoc`):** required only when editing `proto/catalog.proto`
  ```bash
  go install google.golang.org/protobuf/cmd/protoc-gen-go@latest
  go install google.golang.org/grpc/cmd/protoc-gen-go-grpc@latest
  ```
- **SQLite:** Pure-Go driver (`modernc.org/sqlite`) via `database/sql` — no external database installation or CGO compiler required.
- **Redis (Optional — F07):** Local Redis server on `127.0.0.1:6379` when `REDIS_ENABLED=true`.

### Setup Steps
1. **Clone the repository and create your local `.env`:**
   ```powershell
   # PowerShell (Windows)
   Copy-Item .env.example .env
   ```
   ```bash
   # Git Bash / Linux / macOS
   cp .env.example .env
   ```
2. **Download Go dependencies:**
   ```bash
   go mod tidy
   ```
3. **(If modifying `.proto`) Regenerate gRPC stubs:**
   ```powershell
   # Windows PowerShell
   powershell -ExecutionPolicy Bypass -File .\scripts\gen.ps1
   ```
   ```bash
   # Git Bash / Linux / macOS
   bash ./scripts/gen.sh
   ```

> **Security note:** Never commit `.env`, real secrets/tokens, or generated `*.db` files.

---

## 5. Default Ports & Required Services

All addresses are configurable via `.env` (no hardcoded addresses in source code).

| Process / Service | Protocol | Default Address | Required? |
| :--- | :--- | :--- | :--- |
| `cmd/catalog` | gRPC / Protobuf | `127.0.0.1:9092` | Yes (separate process) |
| `cmd/backend` | HTTP REST + WebSocket (`/ws`) | `127.0.0.1:8080` | Yes |
| `cmd/backend` | TCP Progress Sync | `127.0.0.1:9090` | Yes (same process as Backend) |
| `cmd/backend` | UDP Chapter Alerts | `127.0.0.1:9091` | Yes (same process as Backend) |
| `cmd/tui` | Client UI | Connects to Backend | Yes (launch 2+ terminals for multi-client demos) |
| `redis-server` | Redis Cache (F07) | `127.0.0.1:6379` | Optional (`REDIS_ENABLED=false` by default) |

---

## 6. How to Run (3 Independent Terminals)

Start each process in its own terminal from the repository root:

1. **Terminal 1 — Start the gRPC Manga Catalog Service:**
   ```bash
   go run ./cmd/catalog
   ```
   *(Auto-initializes `catalog.db` and imports `data/manga_seed.json` on first run if empty.)*

2. **Terminal 2 — Start the Go/Gin Backend:**
   ```bash
   go run ./cmd/backend
   ```
   *(Auto-initializes `backend.db` and starts HTTP `:8080`, WebSocket `/ws`, TCP `:9090`, and UDP `:9091`.)*

3. **Terminal 3 — Start the Go `tview` TUI Client:**
   ```bash
   go run ./cmd/tui
   ```

4. **Terminal 4 (Multi-Client Demo — TCP Sync / UDP Alerts / WebSocket Chat):**
   ```bash
   go run ./cmd/tui
   ```

### Triggering a Demo Chapter Release (F04 — UDP Alert)
```bash
curl -X POST http://127.0.0.1:8080/api/admin/manga/one-piece/release \
  -H "Content-Type: application/json" \
  -H "X-Admin-Key: demo-admin-release-key" \
  -d '{"total_chapters": 1135}'
```

---

## 7. Demo Accounts & Automated Tests

### Demo Accounts (Register via TUI or Seed)
| Username | Password | Usage in Live Demo |
| :--- | :--- | :--- |
| `alice` | `alice123` | Same-user multi-session TCP sync (TUI A & TUI B), WebSocket room `general` |
| `bob` | `bob123` | WebSocket room `general` peer, UDP subscribed receiver |
| `charlie` | `charlie123` | Cross-user isolation check (TCP & library), WebSocket room `spoilers`, unsubscribed UDP check |

### Running Tests
```bash
# Run all unit & integration tests
go test -v ./...

# Run with race detector (where CGO/race is supported)
go test -race ./...

# Verify all 3 binaries compile cleanly
go build ./...
```

---

## 8. Implementation Roadmap & Progress Tracker

### Phase 0 — Project Initialization (Week 1)
- [x] Initialize GitHub repository (`NET-CENTRIC-GROUP03_PROJECT`), Go module (`mangahub`), `.gitignore`, `.env.example`, and `docs/CONTRACTS.md` (Minh Đức)
- [ ] Define `proto/catalog.proto`, stub generation scripts (`scripts/gen.*`), and generate `gen/catalogpb` (Minh Đức)
- [ ] Finalize SQLite schemas (`data/catalog.sql`, `data/backend.sql`), 30-manga seed dataset (`data/manga_seed.json`), `internal/config`, and `internal/protocol` (Minh Đức)

### Phase 1 — Core HTTP, Persistence & Baseline TUI (Weeks 1–2)
- [ ] **F01:** Register/Login with bcrypt password hashing, JWT middleware, and `backend.db` persistence
- [ ] **F06 (Core):** Standalone gRPC Catalog Service (`SearchManga`, `GetManga`, `UpdateChapters`) backed by `catalog.db`
- [ ] **F02:** Gin `/api/manga` & `/api/manga/:id` calling Catalog Service via gRPC with bounded deadlines and `503` error handling
- [ ] **F03 (HTTP):** Personal library endpoints (`/api/library`, `PUT /api/library/:mangaId/progress`) with validation & `version` increment
- [ ] **TUI Baseline:** `tview` Login/Register, Manga Browser, Manga Details, and My Library screens

### Phase 2 — Real-Time Network Protocols (Weeks 3–6)
- [ ] **F03 (TCP):** TCP Hub (`:9090`), NDJSON framing, JWT session handshake, and live same-user progress push with cross-user isolation
- [ ] **F04 (UDP):** UDP subscriber registry (`:9091`), admin chapter release endpoint (`gRPC` update -> `UDP` broadcast), and resilient send handling
- [ ] **F05 (WebSocket):** Gorilla WebSocket Hub (`/ws`), room join/leave isolation, and safe disconnect cleanup

### Phase 3 — Full TUI Wiring, Verification & Report (Weeks 7–11)
- [ ] Wire TCP, UDP, and WebSocket background listeners safely into `tview` via `app.QueueUpdateDraw`
- [ ] Add automated tests covering normal/negative cases, unauthorized access, restart persistence, and gRPC unavailable handling
- [ ] *(Optional — F07)* Redis cache-aside on `GET /api/manga/:id` (`TTL=30s`, `X-Cache: HIT|MISS`, invalidation, graceful fallback)
- [ ] Complete `REPORT.pdf` (4–5 pages) and package final submission `Group03_MangaHub.zip`

---

## 9. Git Workflow & Contribution Rules

- **Protected `main` branch:** Never commit or push directly to `main` after initial setup.
- **Branch naming:** `feat/<feature-name>`, `fix/<bug-name>`, `test/<scope>`, `docs/<topic>`, `chore/<task>`.
- **Commit messages (English, Conventional Commits):** e.g., `feat(catalog): implement SearchManga and GetManga gRPC handlers`.
- **Pull Requests:** Verify `go build ./...` and `go test ./...` pass locally before opening a PR for peer review.
- **Technical Contracts:** See [`docs/CONTRACTS.md`](docs/CONTRACTS.md) before changing any endpoint, JSON payload, or DB column.

---

## 10. Known Limitations

- **UDP Best-Effort Delivery:** Chapter release alerts over UDP intentionally do not guarantee delivery across packet loss or offline clients.
- **Localhost Scope:** Designed for local multi-process execution (`127.0.0.1`); TLS termination, Docker orchestration, and cloud deployment are outside project scope.
- **Metadata Only:** MangaHub stores catalog metadata and user reading progress; it does not host or serve copyrighted manga images/pages.