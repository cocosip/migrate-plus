package opengauss

import (
	"database/sql"
	"testing"
)

func TestScriptPreflightPreservesNativeSQL(t *testing.T) {
	for _, script := range []string{
		"", " -- comment\n /* nested /* comment */ ok */ ", "CREATE TABLE t (id bigint); INSERT INTO t VALUES (1);",
		`SELECT 'COPY t FROM STDIN; \\copy', "COPY", 'it''s fine';`,
		`DO $$ BEGIN RAISE NOTICE 'COPY t FROM STDIN;'; END $$;`,
		`CREATE FUNCTION f() RETURNS text AS $body$ BEGIN RETURN '\\copy;'; END; $body$ LANGUAGE plpgsql;`,
		`SELECT E'escaped\'; COPY text;'; SELECT 1;`,
		committedScript, "BEGIN TRANSACTION; SELECT 1; ROLLBACK;",
		`SELECT (1 / 2); -- COPY t FROM STDIN`,
	} {
		if err := validateScript(script, capabilities{mode: "A", standardStrings: true}); err != nil {
			t.Errorf("rejected %q: %v", script, err)
		}
	}
}

func TestScriptPreflightRejectsProtocolAndClientCommandsBeforeExecution(t *testing.T) {
	for _, script := range []string{
		"COPY t FROM STDIN;\n1\n\\.", "SELECT 1; /* comment */ COPY t TO STDOUT;", "COPY t FROM '/server/file';",
		"-- comment\rCOPY t FROM STDIN;", "-- comment\r\nCOPY t FROM STDIN;",
		"SELECT '\x81\x5c'; COPY t FROM STDIN; --';",
		"SELECT '\x80';",
		"\\copy t from 'file'", "SELECT 1;\n\\i file.sql", "DELIMITER $$", "SOURCE file.sql", "SELECT 1;\n/\n",
		"SELECT 'unclosed", "SELECT $$unclosed", "SELECT /* unclosed", "SELECT q'[unclosed", "SELECT \x00",
		"DECLARE x int; BEGIN NULL; END;", "BEGIN NULL; END;", "CREATE PROCEDURE p() AS BEGIN NULL; END;",
	} {
		if err := validateScript(script, capabilities{mode: "A", standardStrings: true}); err == nil {
			t.Errorf("accepted unsafe script %q", script)
		}
	}
}

func TestScriptPreflightUsesEffectiveStringEscaping(t *testing.T) {
	script := `SELECT 'escaped\'; COPY hidden;'; SELECT 1;`
	if err := validateScript(script, capabilities{mode: "PG", standardStrings: false}); err != nil {
		t.Fatal(err)
	}
	if err := validateScript(script, capabilities{mode: "PG", standardStrings: true}); err == nil {
		t.Fatal("accepted COPY after a standard-conforming string")
	}
}

func TestScriptPreflightDoesNotTreatQAsAlternativeQuote(t *testing.T) {
	for _, prefix := range []string{"q", "Q", "nq", "NQ"} {
		script := "SELECT " + prefix + "'[x'; COPY items FROM STDIN; --]';"
		if err := validateScript(script, capabilities{mode: "A", standardStrings: true}); err == nil {
			t.Errorf("A mode treated %s'[...]' as a quote and hid COPY", prefix)
		}
	}
}

func TestScriptPreflightPreservesContinuedEscapeStrings(t *testing.T) {
	for _, mode := range []string{"A", "B", "PG"} {
		caps := capabilities{mode: mode, standardStrings: true}
		for _, gap := range []string{"\n", "\r\n", " -- continuation\n", "\n -- continuation\n"} {
			script := "SELECT E'prefix'" + gap + "'\\''; COPY t FROM STDIN; --';"
			if err := validateScript(script, caps); err == nil {
				t.Errorf("accepted COPY after continued escape string in %s: %q", mode, script)
			}
			script = "SELECT E'prefix'" + gap + "'it\\'s still a string; COPY t FROM STDIN;';"
			if err := validateScript(script, caps); err != nil {
				t.Errorf("rejected valid continued escape string in %s: %v", mode, err)
			}
		}
	}
}

func TestScriptPreflightQuotesIdentifiersByCompatibilityMode(t *testing.T) {
	b := capabilities{mode: "B", standardStrings: true}
	for _, script := range []string{
		"CREATE TABLE `items` (`id` int); INSERT INTO `items` VALUES (1);",
		"SELECT U&\"we`ird\" FROM `t`;",
		"SELECT '`' AS literal; SELECT 1;",
		"SELECT 1; -- trailing ` comment",
		"SELECT 1; /* ` */ SELECT 2;",
		"CREATE TABLE `x` AS SELECT '``; COPY hidden;';",
	} {
		if err := validateScript(script, b); err != nil {
			t.Errorf("B mode rejected %q: %v", script, err)
		}
	}
	for _, script := range []string{
		"SELECT `unterminated",
		"SELECT `x``;",
		"COPY `items` FROM STDIN;",
		"SELECT 1; COPY `items` TO STDOUT;",
		"SELECT 1; /* comment */ COPY `items` FROM '/tmp/file';",
	} {
		if err := validateScript(script, b); err == nil {
			t.Errorf("B mode accepted unsafe script %q", script)
		}
	}
	for _, mode := range []string{"A", "C", "D", "PG"} {
		if err := validateScript("SELECT `items` FROM `t`;", capabilities{mode: mode, standardStrings: true}); err == nil {
			t.Errorf("%s mode accepted backtick identifiers", mode)
		}
	}
}

func TestScriptPreflightAcceptsPositionalParameters(t *testing.T) {
	for _, mode := range []string{"A", "B", "C", "D", "PG"} {
		caps := capabilities{mode: mode, standardStrings: true}
		for _, script := range []string{
			"PREPARE p(int) AS SELECT $1;",
			"SELECT $1 + $2, $10::text;",
		} {
			if err := validateScript(script, caps); err != nil {
				t.Errorf("%s mode rejected positional parameter %q: %v", mode, script, err)
			}
		}
		for _, script := range []string{"SELECT $tag$unclosed;", "SELECT $;"} {
			if err := validateScript(script, caps); err == nil {
				t.Errorf("%s mode accepted invalid dollar token %q", mode, script)
			}
		}
	}
}

func TestBCapabilitiesReadDolphinStringAndCommentSettings(t *testing.T) {
	present := func(value string) sql.NullString { return sql.NullString{String: value, Valid: true} }
	caps, err := scriptCapabilities("B", "on", "UTF8", present("on"), present("sql_mode_strict,escape_quotes"))
	if err != nil || !caps.hashComments || !caps.escapeDoubleQuotes {
		t.Fatalf("B default capabilities = %+v, %v", caps, err)
	}
	caps, err = scriptCapabilities("B", "on", "UTF8", present("off"), present("sql_mode_strict"))
	if err != nil || caps.hashComments || caps.escapeDoubleQuotes {
		t.Fatalf("B disabled settings = %+v, %v", caps, err)
	}
	for _, tc := range []struct {
		bCompatibility, sqlMode sql.NullString
	}{
		{sql.NullString{}, sql.NullString{}},
		{present("on"), sql.NullString{}},
		{present("maybe"), present("escape_quotes")},
	} {
		if _, err := scriptCapabilities("B", "on", "UTF8", tc.bCompatibility, tc.sqlMode); err == nil {
			t.Errorf("accepted invalid B settings %+v", tc)
		}
	}
	// Non-B modes do not depend on the dolphin settings.
	if _, err := scriptCapabilities("PG", "on", "UTF8", sql.NullString{}, sql.NullString{}); err != nil {
		t.Fatal(err)
	}
}

func TestBScriptPreflightUsesDoubleQuoteAndHashCommentSettings(t *testing.T) {
	enabled := capabilities{mode: "B", standardStrings: true, hashComments: true, escapeDoubleQuotes: true}
	for _, script := range []string{
		`INSERT INTO t VALUES ("ab\"c");`,
		`SELECT "a\"b"; SELECT 1;`,
		"# don't\nSELECT 1;",
		"SELECT 1; # don't\nSELECT 2;",
	} {
		if err := validateScript(script, enabled); err != nil {
			t.Errorf("B mode rejected valid %q: %v", script, err)
		}
	}
	for _, script := range []string{
		"SELECT \"a\\\"b\"; COPY items FROM STDIN; -- \"",
		"SELECT 1; # don't\nCOPY items FROM STDIN;\n# won't\nSELECT 2;",
	} {
		if err := validateScript(script, enabled); err == nil {
			t.Errorf("B mode accepted COPY hidden by string/comment syntax: %q", script)
		}
	}

	disabled := capabilities{mode: "B", standardStrings: true}
	if err := validateScript(`SELECT "a""b";`, disabled); err != nil {
		t.Errorf("B mode rejected doubled double quote: %v", err)
	}
	if err := validateScript(`SELECT "a\"b";`, disabled); err == nil {
		t.Error("B mode accepted backslash-escaped quote without escape_quotes")
	}
	if err := validateScript("# don't\nSELECT 1;", disabled); err == nil {
		t.Error("B mode treated # as a comment without b_compatibility_mode")
	}
}

func FuzzScriptPreflight(f *testing.F) {
	for _, script := range []string{"SELECT 1;", "COPY t FROM STDIN;", "DO $$ BEGIN NULL; END $$;", "/* nested /* */ */", "q'[quote]'", "SELECT `x`;"} {
		f.Add(script, true)
	}
	f.Fuzz(func(_ *testing.T, script string, standardStrings bool) {
		_ = validateScript(script, capabilities{mode: "A", standardStrings: standardStrings})
	})
}
