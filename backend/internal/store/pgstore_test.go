package store

import (
	"context"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgtype"
)

func TestPGStoreSQLHardening(t *testing.T) {
	for name, sqlText := range map[string]string{
		"hybridMediaSearchSQL": hybridMediaSearchSQL,
		"hybridSceneSearchSQL": hybridSceneSearchSQL,
	} {
		if !strings.Contains(sqlText, "sem_raw AS MATERIALIZED") {
			t.Errorf("%s missing MATERIALIZED hint on sem_raw CTE", name)
		}
		if !strings.Contains(sqlText, "fts_raw AS MATERIALIZED") {
			t.Errorf("%s missing MATERIALIZED hint on fts_raw CTE", name)
		}
		if strings.Count(sqlText, "LIMIT GREATEST($3::int * 2, 40)") != 2 {
			t.Errorf("%s expected LIMIT GREATEST($3::int * 2, 40) on both sem_raw and fts_raw branches", name)
		}
		if strings.Contains(sqlText, "$3 * 2") {
			t.Errorf("%s contains untyped `$3 * 2` which causes PostgreSQL SQLSTATE 42725 (operator is not unique: unknown * integer)", name)
		}
	}

	if !strings.Contains(updateMediaSQL, "WHEN $5::boolean THEN NULL") {
		t.Errorf("updateMediaSQL must explicitly cast $5::boolean and clear text_emb to NULL")
	}
	if !strings.Contains(updateSceneCaptionSQL, "WHEN $4::boolean THEN NULL") {
		t.Errorf("updateSceneCaptionSQL must explicitly cast $4::boolean and clear text_emb to NULL")
	}

	// Verify pgx/v5 parameter encoding for unregistered custom OID (halfvec), int4, and bool.
	m := pgtype.NewMap()
	const fakeHalfvecOID uint32 = 99999
	var nilVec *string
	if buf, err := m.Encode(fakeHalfvecOID, pgtype.TextFormatCode, nilVec, nil); err != nil || buf != nil {
		t.Fatalf("expected nil *string to encode as SQL NULL for halfvec OID, got buf=%v err=%v", buf, err)
	}
	vecLit := "[0.100000,0.200000]"
	if buf, err := m.Encode(fakeHalfvecOID, pgtype.TextFormatCode, &vecLit, nil); err != nil || string(buf) != vecLit {
		t.Fatalf("expected non-nil *string to encode as text for halfvec OID, got buf=%q err=%v", string(buf), err)
	}
	if _, err := m.Encode(pgtype.Int4OID, pgtype.BinaryFormatCode, 30, nil); err != nil {
		t.Fatalf("expected Go int to encode for int4 OID: %v", err)
	}
	if _, err := m.Encode(pgtype.BoolOID, pgtype.BinaryFormatCode, true, nil); err != nil {
		t.Fatalf("expected Go bool to encode for bool OID: %v", err)
	}
}

func TestMemStoreClearTextEmbOnEmptyOrWhitespace(t *testing.T) {
	ctx := context.Background()
	s := NewDemoMemStore()
	m1 := "aaaaaaaa-aaaa-aaaa-aaaa-aaaaaaaaaaa1"
	vec := []float32{0.0, 1.0, 0.0, 0.0}

	desc := "bright cyberpunk skyline"
	if err := s.UpdateMedia(ctx, m1, nil, &desc, vec, false); err != nil {
		t.Fatalf("seed media text_emb: %v", err)
	}
	if _, ok := s.mediaTextEmb[m1]; !ok {
		t.Fatalf("expected media text_emb to be stored")
	}

	// Updating only title (description == nil) must preserve existing text_emb.
	newTitle := "Title Only Update"
	if err := s.UpdateMedia(ctx, m1, &newTitle, nil, nil, false); err != nil {
		t.Fatalf("title-only update failed: %v", err)
	}
	if _, ok := s.mediaTextEmb[m1]; !ok {
		t.Fatalf("title-only update must preserve existing media text_emb")
	}

	// Clearing description with whitespace must drop text_emb even if clearTextEmb=false.
	ws := "   \t\n  "
	if err := s.UpdateMedia(ctx, m1, nil, &ws, nil, false); err != nil {
		t.Fatalf("clear media description failed: %v", err)
	}
	if _, ok := s.mediaTextEmb[m1]; ok {
		t.Fatalf("expected media text_emb to be deleted after whitespace description")
	}

	// Scene caption embedding set then cleared with empty string.
	if err := s.UpdateSceneCaption(ctx, "sc-1", "rooftop rain scene", vec, false); err != nil {
		t.Fatalf("seed scene text_emb: %v", err)
	}
	if _, ok := s.sceneTextEmb["sc-1"]; !ok {
		t.Fatalf("expected scene text_emb to be stored")
	}
	if err := s.UpdateSceneCaption(ctx, "sc-1", "   ", nil, false); err != nil {
		t.Fatalf("clear scene caption failed: %v", err)
	}
	if _, ok := s.sceneTextEmb["sc-1"]; ok {
		t.Fatalf("expected scene text_emb to be deleted after whitespace caption")
	}
}
