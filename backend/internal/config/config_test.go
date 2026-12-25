package config

import "testing"

func TestNeonAutoScaleToZeroDefaults(t *testing.T) {
	t.Setenv("DATABASE_URL", "postgresql://user:pass@ep-cool-123.ap-southeast-1.aws.neon.tech/neondb?sslmode=require")
	t.Setenv("CACHE_POLL_SEC", "")
	t.Setenv("DISABLE_PG_LISTEN", "auto")

	cfg := Load("nonexistent.env")
	if !cfg.DisablePGListen {
		t.Fatalf("expected DisablePGListen=true for Neon URL, got false")
	}
	if cfg.CachePollSec != 0 {
		t.Fatalf("expected CachePollSec=0 for Neon URL, got %d", cfg.CachePollSec)
	}
}

func TestNeonExplicitOverridesAndStandardPostgresDefaults(t *testing.T) {
	t.Setenv("DATABASE_URL", "postgresql://user:pass@ep-cool-123.ap-southeast-1.aws.neon.tech/neondb?sslmode=require")
	t.Setenv("CACHE_POLL_SEC", "120")
	t.Setenv("DISABLE_PG_LISTEN", "false")

	cfg := Load("nonexistent.env")
	if cfg.DisablePGListen {
		t.Fatalf("expected explicit DISABLE_PG_LISTEN=false override to win")
	}
	if cfg.CachePollSec != 120 {
		t.Fatalf("expected CachePollSec=120, got %d", cfg.CachePollSec)
	}

	t.Setenv("DATABASE_URL", "postgres://user:pass@ec2-1-2-3-4.compute-1.amazonaws.com:5432/db?sslmode=require")
	t.Setenv("CACHE_POLL_SEC", "")
	t.Setenv("DISABLE_PG_LISTEN", "auto")

	std := Load("nonexistent.env")
	if std.DisablePGListen {
		t.Fatalf("expected DisablePGListen=false for non-Neon Postgres")
	}
	if std.CachePollSec != 60 {
		t.Fatalf("expected default CachePollSec=60 for non-Neon Postgres, got %d", std.CachePollSec)
	}
}
