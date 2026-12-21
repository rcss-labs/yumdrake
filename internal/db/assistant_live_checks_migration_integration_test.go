//go:build integration

package db

import (
	"context"
	"encoding/json"
	"reflect"
	"testing"

	"github.com/rcss-labs/yumdrake/internal/testutil/testdb"
)

const (
	beforeLiveChecksOff = 56 // 00056_assistant_redesign.sql
	liveChecksOff       = 57 // 00057_assistant_live_checks_off.sql
)

func TestLiveChecksMigrationTurnsTheCategoryOffForStoredSettings(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct{ before, after string }{
		"adds it to the stored list": {
			`{"enabled": true, "features": {"off": ["ask"], "categories_off": ["docs"], "tools_off": []}}`,
			`{"enabled": true, "features": {"off": ["ask"], "categories_off": ["docs", "live_aws"], "tools_off": []}}`},
		"leaves a list that has it": {
			`{"features": {"off": [], "categories_off": ["live_aws", "docs"], "tools_off": []}}`,
			`{"features": {"off": [], "categories_off": ["live_aws", "docs"], "tools_off": []}}`},
		"creates the list when the switches have none": {
			`{"features": {"off": []}}`,
			`{"features": {"off": [], "categories_off": ["live_aws"]}}`},
		"leaves a document without switches to the default": {
			`{"enabled": true}`,
			`{"enabled": true}`},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			dbURL := testdb.New(t)
			provider := newMigrationProvider(t, dbURL)
			if _, err := provider.UpTo(ctx, beforeLiveChecksOff); err != nil {
				t.Fatalf("migrate to %d: %v", beforeLiveChecksOff, err)
			}
			conn := openOwnerConn(t, dbURL)
			if _, err := conn.Exec(ctx, `INSERT INTO instance_settings (key, value) VALUES ('assistant', $1::jsonb)`, tc.before); err != nil {
				t.Fatalf("insert: %v", err)
			}
			if _, err := provider.UpTo(ctx, liveChecksOff); err != nil {
				t.Fatalf("migrate to %d: %v", liveChecksOff, err)
			}
			var raw []byte
			if err := conn.QueryRow(ctx, `SELECT value FROM instance_settings WHERE key = 'assistant'`).Scan(&raw); err != nil {
				t.Fatalf("read: %v", err)
			}
			var got, want any
			if err := json.Unmarshal(raw, &got); err != nil {
				t.Fatalf("decode: %v", err)
			}
			_ = json.Unmarshal([]byte(tc.after), &want)
			if !reflect.DeepEqual(got, want) {
				t.Errorf("document = %s, want %s", raw, tc.after)
			}
		})
	}
}
