package kingbase

import (
	"strings"
	"testing"
)

func TestScriptPreflightPreservesNativeSQL(t *testing.T) {
	caps := capabilities{mode: modePG, standardStrings: true}
	for _, script := range []string{
		"", " -- comment\n /* nested /* comment */ ok */ ", "CREATE TABLE t (id bigint); INSERT INTO t VALUES (1);",
		`SELECT 'COPY t FROM STDIN; \\copy', "COPY", 'it''s fine';`,
		`DO $$ BEGIN RAISE NOTICE 'COPY t FROM STDIN;'; END $$;`,
		`CREATE FUNCTION f() RETURNS text AS $body$ BEGIN RETURN '\\copy;'; END; $body$ LANGUAGE plpgsql;`,
		`SELECT E'escaped\'; COPY text;'; SELECT 1;`,
		`SELECT q'[COPY t FROM STDIN; it''s fine]';`,
		`SELECT (1 / 2); -- COPY t FROM STDIN`,
	} {
		if err := validateScript(script, caps); err != nil {
			t.Errorf("rejected %q: %v", script, err)
		}
	}
}

func TestScriptPreflightModeQuoting(t *testing.T) {
	for _, tc := range []struct {
		mode, script string
		ok           bool
	}{
		{modeMySQL, "SELECT `a;b` FROM t; -- ;", true},
		{modeMySQL, "SELECT q'[a;b]' FROM t;", true},
		{modeOracle, "SELECT q'[a;b]' FROM t;", true},
		{modeOracle, "SELECT `a` FROM t;", false},
		{modeSQLServer, "SELECT [a;b] FROM t;", true},
		{modeSQLServer, "SELECT [a]];b] FROM t;", true},
		{modeSQLServer, "SELECT [a FROM t;", false},
		{modePG, "SELECT `a` FROM t;", false},
	} {
		caps := capabilities{mode: tc.mode, standardStrings: true}
		err := validateScript(tc.script, caps)
		if (err == nil) != tc.ok {
			t.Errorf("mode %s script %q: err=%v, want ok=%v", tc.mode, tc.script, err, tc.ok)
		}
	}
}

func TestScriptPreflightRejectsProtocolAndClientCommandsBeforeExecution(t *testing.T) {
	caps := capabilities{mode: modePG, standardStrings: true}
	for _, script := range []string{
		"COPY t FROM STDIN;\n1\n\\.", "SELECT 1; /* comment */ COPY t TO STDOUT;", "COPY t FROM '/server/file';",
		"-- comment\rCOPY t FROM STDIN;", "-- comment\r\nCOPY t FROM STDIN;",
		"SELECT '\x81\x5c'; COPY t FROM STDIN; --';",
		"SELECT '\x80';",
		"\\copy t from 'file'", "SELECT 1;\n\\i file.sql", "DELIMITER $$", "SOURCE file.sql", "SELECT 1;\n/\n",
		"SELECT 'unclosed", "SELECT $$unclosed", "SELECT /* unclosed", "SELECT q'[unclosed", "SELECT \x00",
		"DECLARE x int; BEGIN NULL; END;", "BEGIN NULL; END;", "CREATE PROCEDURE p() AS BEGIN NULL; END;",
	} {
		if err := validateScript(script, caps); err == nil {
			t.Errorf("accepted unsafe script %q", script)
		}
	}
}

func TestScriptPreflightAllowsTransactionBegin(t *testing.T) {
	for _, mode := range []string{modePG, modeOracle, modeMySQL, modeSQLServer} {
		caps := capabilities{mode: mode, standardStrings: true}
		if err := validateScript("BEGIN TRANSACTION; SELECT 1; ROLLBACK TRANSACTION;", caps); err != nil {
			t.Errorf("mode %s rejected transaction syntax: %v", mode, err)
		}
		if err := validateScript("BEGIN; SELECT 1; COMMIT;", caps); err != nil {
			t.Errorf("mode %s rejected transaction syntax: %v", mode, err)
		}
	}
}

func TestScriptPreflightUsesEffectiveStringEscaping(t *testing.T) {
	script := `SELECT 'escaped\'; COPY hidden;'; SELECT 1;`
	if err := validateScript(script, capabilities{mode: modePG, standardStrings: false}); err != nil {
		t.Fatal(err)
	}
	if err := validateScript(script, capabilities{mode: modePG, standardStrings: true}); err == nil {
		t.Fatal("accepted COPY after a standard-conforming string")
	}
}

func TestScriptPreflightPreservesContinuedEscapeStrings(t *testing.T) {
	caps := capabilities{mode: modePG, standardStrings: true}
	for _, gap := range []string{"\n", "\r\n", " -- continuation\n", "\n -- continuation\n"} {
		script := "SELECT E'prefix'" + gap + "'\\''; COPY t FROM STDIN; --';"
		if err := validateScript(script, caps); err == nil {
			t.Errorf("accepted COPY after continued escape string: %q", script)
		}
		script = "SELECT E'prefix'" + gap + "'it\\'s still a string; COPY t FROM STDIN;';"
		if err := validateScript(script, caps); err != nil {
			t.Errorf("rejected valid continued escape string: %v", err)
		}
	}
}

func TestScriptCapabilities(t *testing.T) {
	for _, mode := range []string{modePG, "PG", modeOracle, modeMySQL, modeSQLServer} {
		caps, err := scriptCapabilities(mode, "on", "UTF8")
		if err != nil || !caps.standardStrings {
			t.Fatalf("mode %q: %+v %v", mode, caps, err)
		}
	}
	for _, tc := range []struct{ mode, standard, encoding, want string }{
		{modePG, "on", "LATIN1", "client_encoding UTF8"},
		{"unknown", "on", "UTF8", "unsupported database_mode"},
		{modePG, "maybe", "UTF8", "string escaping"},
	} {
		if _, err := scriptCapabilities(tc.mode, tc.standard, tc.encoding); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("capabilities %+v = %v, want %q", tc, err, tc.want)
		}
	}
}

func FuzzScriptPreflight(f *testing.F) {
	for _, script := range []string{"SELECT 1;", "COPY t FROM STDIN;", "DO $$ BEGIN NULL; END $$;", "/* nested /* */ */", "q'[quote]'", "SELECT [a]];b]"} {
		f.Add(script, modePG, true)
	}
	f.Fuzz(func(_ *testing.T, script, mode string, standardStrings bool) {
		_ = validateScript(script, capabilities{mode: mode, standardStrings: standardStrings})
	})
}
