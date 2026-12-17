package kingbase

import (
	"strings"
	"testing"
	"time"

	kb "github.com/cocosip/go-kingbase"
)

func TestParseURL(t *testing.T) {
	native, config, err := parseURL("kingbase://u:p%40ss@localhost:54321/appdb?sslmode=require&search_path=app&x-migrations-table=History&x-statement-timeout=250")
	if err != nil {
		t.Fatal(err)
	}
	if native.User != "u" || native.Password != "p@ss" || native.Host != "localhost" || native.Port != 54321 || native.Database != "appdb" {
		t.Fatalf("native connection = %+v", native)
	}
	if native.SearchPath != "app" || native.SSLMode != kb.SSLRequire {
		t.Fatalf("native options = search_path %q sslmode %v", native.SearchPath, native.SSLMode)
	}
	if config.MigrationsTable != "History" || config.StatementTimeout != 250*time.Millisecond {
		t.Fatalf("migration config = %+v", config)
	}
}

func TestParseURLDefaultsAndEncodedPassword(t *testing.T) {
	native, config, err := parseURL("kingbase://u:p%23ss@localhost/app")
	if err != nil {
		t.Fatal(err)
	}
	if native.Password != "p#ss" {
		t.Fatalf("decoded password = %q", native.Password)
	}
	if native.SSLMode != kb.SSLRequire || native.Port != 54321 {
		t.Fatalf("native defaults = sslmode %v port %d", native.SSLMode, native.Port)
	}
	if config.MigrationsTable != DefaultMigrationsTable || config.StatementTimeout != 0 {
		t.Fatalf("config defaults = %+v", config)
	}
}

func TestParseURLRejectsInvalidOptions(t *testing.T) {
	base := "kingbase://user:secret@localhost/app?"
	for _, suffix := range []string{
		"x-unknown=1", "x-migrations-table=", "x-migrations-table=1bad", "x-migrations-table=" + strings.Repeat("a", 64),
		"x-migrations-table=good&x-migrations-table=other", "x-statement-timeout=0", "x-statement-timeout=-1",
		"x-migrations-table=good&X-Migrations-Table=other",
		"x-statement-timeout=abc", "x-statement-timeout=99999999999999999",
		"sslmode=require&sslmode=disable", "wire_protocol=mysql", "target_session_attrs=read-only",
		"sslmode=bogus",
	} {
		if _, _, err := parseURL(base + suffix); err == nil || !strings.HasPrefix(err.Error(), "kingbase:") {
			t.Errorf("suffix %q accepted: %v", suffix, err)
		}
	}
	for _, raw := range []string{
		"postgres://user:secret@localhost/app", "oracle://user:secret@localhost/app",
		"kingbase://user:secret@localhost/%zz", "kingbase://user:secret@localhost/app#fragment",
		"kingbase://user:p#ss@localhost/app",
	} {
		if _, _, err := parseURL(raw); err == nil || !strings.HasPrefix(err.Error(), "kingbase:") {
			t.Errorf("URL %q accepted: %v", raw, err)
		}
	}
}

func TestParseURLDoesNotLeakCredentials(t *testing.T) {
	for _, raw := range []string{
		"kingbase://user:supersecret@localhost/app?sslmode=bogus",
		"kingbase://user:supersecret@localhost/app?unknown_native_option=1",
	} {
		_, _, err := parseURL(raw)
		if err == nil {
			t.Fatalf("%s accepted", raw)
		}
		if strings.Contains(err.Error(), "supersecret") {
			t.Fatalf("parse error leaked password: %v", err)
		}
	}
}

func TestParseURLPreservesNativeQueryEncodingAndOrder(t *testing.T) {
	native, config, err := parseURL("kingbase://u:p@localhost/app?search_path=my%20schema&application_name=my%20app&options=-c%20search_path%3Dapp&mode=oracle&compatibilityMode=pg&x-migrations-table=History")
	if err != nil {
		t.Fatal(err)
	}
	if native.SearchPath != "my schema" || native.ApplicationName != "my app" || native.Options != "-c search_path=app" {
		t.Fatalf("native query options changed: search_path=%q application_name=%q options=%q", native.SearchPath, native.ApplicationName, native.Options)
	}
	if native.CompatibilityMode != kb.ModePG {
		t.Fatalf("last compatibility alias did not win: %v", native.CompatibilityMode)
	}
	if config.MigrationsTable != "History" {
		t.Fatalf("migration config = %+v", config)
	}
}

func TestParseURLReadWriteRoutingAllowed(t *testing.T) {
	native, _, err := parseURL("kingbase://u:p@localhost/app?target_session_attrs=read-write")
	if err != nil {
		t.Fatal(err)
	}
	if native.TargetSessionAttrs != kb.TargetSessionReadWrite {
		t.Fatalf("target_session_attrs = %v", native.TargetSessionAttrs)
	}
}

func TestPrepareConfig(t *testing.T) {
	config, err := prepareConfig(nil)
	if err != nil || config.MigrationsTable != DefaultMigrationsTable || config.StatementTimeout != 0 {
		t.Fatalf("defaults = %+v, %v", config, err)
	}
	config, err = prepareConfig(&Config{MigrationsTable: "History_1", StatementTimeout: time.Second})
	if err != nil || config.MigrationsTable != "History_1" || config.StatementTimeout != time.Second {
		t.Fatalf("custom = %+v, %v", config, err)
	}
	for _, table := range []string{"bad-name", "1start", "has space", "a" + strings.Repeat("b", 63)} {
		if _, err := prepareConfig(&Config{MigrationsTable: table}); err == nil || !strings.Contains(err.Error(), "migrations table") {
			t.Errorf("table %q accepted: %v", table, err)
		}
	}
	if _, err := prepareConfig(&Config{StatementTimeout: -time.Second}); err == nil || !strings.Contains(err.Error(), "statement timeout") {
		t.Fatalf("negative timeout accepted: %v", err)
	}
}
