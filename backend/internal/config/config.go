package config

import (
	"bufio"
	"os"
	"strconv"
	"strings"
	"time"
)

// Config holds all runtime settings for the local Media Vault Go service.
type Config struct {
	ListenAddr      string
	DemoMode        bool
	CachePollSec    int
	DisablePGListen bool

	DatabaseURL string

	GoogleClientID     string
	GoogleClientSecret string
	GoogleTokenTarget  string
	GoogleTokenFile    string

	R2AccountID       string
	R2Bucket          string
	R2AccessKeyID     string
	R2SecretAccessKey string
	R2Endpoint        string
	R2PresignTTL      time.Duration

	HFAPIToken   string
	HFEmbedModel string
	HFEmbedURL   string

	MigrationsDir string
}

// Load reads .env (if present) and environment variables into Config.
func Load(envPath string) Config {
	if envPath != "" {
		_ = loadDotEnv(envPath)
	} else {
		_ = loadDotEnv(".env")
		_ = loadDotEnv("../.env")
	}

	ttlSec := getEnvInt("R2_PRESIGN_TTL_SEC", 900)
	if ttlSec < 60 {
		ttlSec = 60
	}
	if ttlSec > 604800 {
		ttlSec = 604800
	}

	dbURL := strings.TrimSpace(os.Getenv("DATABASE_URL"))
	isNeon := strings.Contains(strings.ToLower(dbURL), ".neon.tech")

	// On Neon Postgres Free, default to scale-to-zero friendly settings (no persistent LISTEN or 60s poll)
	// unless explicitly overridden via env vars.
	defaultPoll := 60
	if isNeon {
		defaultPoll = 0
	}
	pollSec := getEnvInt("CACHE_POLL_SEC", defaultPoll)
	if pollSec < 0 {
		pollSec = 0
	} else if pollSec > 0 && pollSec < 5 {
		pollSec = 5
	}

	disableListen := isNeon
	if rawListen := strings.ToLower(strings.TrimSpace(os.Getenv("DISABLE_PG_LISTEN"))); rawListen != "" && rawListen != "auto" {
		disableListen = getEnvBool("DISABLE_PG_LISTEN", isNeon)
	}

	accountID := strings.TrimSpace(os.Getenv("R2_ACCOUNT_ID"))
	endpoint := strings.TrimSpace(os.Getenv("R2_ENDPOINT"))
	if endpoint == "" && accountID != "" {
		endpoint = "https://" + accountID + ".r2.cloudflarestorage.com"
	}

	return Config{
		ListenAddr:         getEnv("LISTEN_ADDR", "127.0.0.1:8787"),
		DemoMode:           getEnvBool("DEMO_MODE", false),
		CachePollSec:       pollSec,
		DisablePGListen:    disableListen,
		DatabaseURL:        dbURL,
		GoogleClientID:     strings.TrimSpace(os.Getenv("GOOGLE_CLIENT_ID")),
		GoogleClientSecret: strings.TrimSpace(os.Getenv("GOOGLE_CLIENT_SECRET")),
		GoogleTokenTarget:  getEnv("GOOGLE_TOKEN_TARGET", "MediaVault/GoogleDriveOAuth"),
		GoogleTokenFile:    strings.TrimSpace(os.Getenv("GOOGLE_TOKEN_FILE")),
		R2AccountID:        accountID,
		R2Bucket:           strings.TrimSpace(os.Getenv("R2_BUCKET")),
		R2AccessKeyID:      strings.TrimSpace(os.Getenv("R2_ACCESS_KEY_ID")),
		R2SecretAccessKey:  strings.TrimSpace(os.Getenv("R2_SECRET_ACCESS_KEY")),
		R2Endpoint:         strings.TrimRight(endpoint, "/"),
		R2PresignTTL:       time.Duration(ttlSec) * time.Second,
		HFAPIToken:         strings.TrimSpace(os.Getenv("HF_API_TOKEN")),
		HFEmbedModel:       getEnv("HF_EMBED_MODEL", "BAAI/bge-m3"),
		HFEmbedURL:         strings.TrimSpace(os.Getenv("HF_EMBED_URL")),
		MigrationsDir:      getEnv("MIGRATIONS_DIR", "db/migrations"),
	}
}

func (c Config) R2Enabled() bool {
	return c.R2Endpoint != "" && c.R2Bucket != "" && c.R2AccessKeyID != "" && c.R2SecretAccessKey != ""
}

func (c Config) DriveOAuthEnabled() bool {
	return c.GoogleClientID != "" && c.GoogleClientSecret != ""
}

func (c Config) EmbedderEnabled() bool {
	return c.HFEmbedURL != "" || c.HFAPIToken != ""
}

func getEnv(key, fallback string) string {
	v := strings.TrimSpace(os.Getenv(key))
	if v == "" {
		return fallback
	}
	return v
}

func getEnvInt(key string, fallback int) int {
	v := strings.TrimSpace(os.Getenv(key))
	if v == "" {
		return fallback
	}
	n, err := strconv.Atoi(v)
	if err != nil {
		return fallback
	}
	return n
}

func getEnvBool(key string, fallback bool) bool {
	v := strings.ToLower(strings.TrimSpace(os.Getenv(key)))
	switch v {
	case "1", "true", "yes", "on":
		return true
	case "0", "false", "no", "off":
		return false
	default:
		return fallback
	}
}

func loadDotEnv(path string) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()

	scanner := bufio.NewScanner(f)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		if strings.HasPrefix(line, "export ") {
			line = strings.TrimSpace(strings.TrimPrefix(line, "export "))
		}
		idx := strings.IndexByte(line, '=')
		if idx <= 0 {
			continue
		}
		key := strings.TrimSpace(line[:idx])
		val := strings.TrimSpace(line[idx+1:])
		if len(val) >= 2 && ((val[0] == '"' && val[len(val)-1] == '"') || (val[0] == '\'' && val[len(val)-1] == '\'')) {
			val = val[1 : len(val)-1]
		}
		if _, exists := os.LookupEnv(key); !exists {
			_ = os.Setenv(key, val)
		}
	}
	return scanner.Err()
}
