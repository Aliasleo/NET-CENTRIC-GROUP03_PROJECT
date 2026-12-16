package config

import (
	"bufio"
	"log"
	"os"
	"strconv"
	"strings"
	"time"
)

type Config struct {
	// Server listen addresses
	HTTPAddr        string
	TCPAddr         string
	UDPAddr         string
	GRPCCatalogAddr string

	// Client target addresses
	BackendHTTPURL string
	BackendWSURL   string
	BackendTCPAddr string
	BackendUDPAddr string
	GRPCTimeout    time.Duration

	// SQLite paths & seed file
	BackendDBPath string
	CatalogDBPath string
	SeedFilePath  string

	// Security & demo admin key
	JWTSecret      string
	JWTExpiryHours int
	AdminAPIKey    string

	// Optional Redis cache (F07)
	RedisEnabled    bool
	RedisAddr       string
	RedisTTLSeconds int
}

// Load reads optional .env file first (without overriding OS env vars) and returns Config with safe defaults.
func Load(envFiles ...string) Config {
	if len(envFiles) == 0 {
		envFiles = []string{".env"}
	}
	for _, f := range envFiles {
		loadDotEnv(f)
	}

	timeoutMS := getEnvInt("GRPC_TIMEOUT_MS", 2000)

	return Config{
		HTTPAddr:        getEnv("HTTP_ADDR", "127.0.0.1:8080"),
		TCPAddr:         getEnv("TCP_ADDR", "127.0.0.1:9090"),
		UDPAddr:         getEnv("UDP_ADDR", "127.0.0.1:9091"),
		GRPCCatalogAddr: getEnv("GRPC_CATALOG_ADDR", "127.0.0.1:9092"),

		BackendHTTPURL: getEnv("BACKEND_HTTP_URL", "http://127.0.0.1:8080"),
		BackendWSURL:   getEnv("BACKEND_WS_URL", "ws://127.0.0.1:8080/ws"),
		BackendTCPAddr: getEnv("BACKEND_TCP_ADDR", "127.0.0.1:9090"),
		BackendUDPAddr: getEnv("BACKEND_UDP_ADDR", "127.0.0.1:9091"),
		GRPCTimeout:    time.Duration(timeoutMS) * time.Millisecond,

		BackendDBPath: getEnv("BACKEND_DB_PATH", "./backend.db"),
		CatalogDBPath: getEnv("CATALOG_DB_PATH", "./catalog.db"),
		SeedFilePath:  getEnv("SEED_FILE_PATH", "./data/manga_seed.json"),

		JWTSecret:      getEnv("JWT_SECRET", "replace-with-local-dev-secret"),
		JWTExpiryHours: getEnvInt("JWT_EXPIRY_HOURS", 24),
		AdminAPIKey:    getEnv("ADMIN_API_KEY", "demo-admin-release-key"),

		RedisEnabled:    getEnvBool("REDIS_ENABLED", false),
		RedisAddr:       getEnv("REDIS_ADDR", "127.0.0.1:6379"),
		RedisTTLSeconds: getEnvInt("REDIS_TTL_SECONDS", 30),
	}
}

func loadDotEnv(path string) {
	file, err := os.Open(path)
	if err != nil {
		return
	}
	defer file.Close()

	scanner := bufio.NewScanner(file)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		key, val, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		key = strings.TrimSpace(key)
		val = strings.Trim(strings.TrimSpace(val), `"'`)
		if key != "" && os.Getenv(key) == "" {
			_ = os.Setenv(key, val)
		}
	}
	if err := scanner.Err(); err != nil {
		log.Printf("[config] warning: failed to read %s: %v", path, err)
	}
}

func getEnv(key, fallback string) string {
	if v := strings.TrimSpace(os.Getenv(key)); v != "" {
		return v
	}
	return fallback
}

func getEnvInt(key string, fallback int) int {
	if v := strings.TrimSpace(os.Getenv(key)); v != "" {
		if parsed, err := strconv.Atoi(v); err == nil {
			return parsed
		}
	}
	return fallback
}

func getEnvBool(key string, fallback bool) bool {
	if v := strings.TrimSpace(os.Getenv(key)); v != "" {
		if parsed, err := strconv.ParseBool(v); err == nil {
			return parsed
		}
	}
	return fallback
}
