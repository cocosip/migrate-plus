package opengauss

import (
	"regexp"
	"strings"
	"testing"

	"github.com/DATA-DOG/go-sqlmock"
)

func TestInitializationSupportsNativeCompatibilityModes(t *testing.T) {
	for _, mode := range []string{"A", "B", "C", "D", "PG"} {
		t.Run(mode, func(t *testing.T) {
			g, _ := initializedDriverWithMode(t, mode)
			if g.caps.mode != mode {
				t.Fatalf("capabilities mode = %q, want %q", g.caps.mode, mode)
			}
		})
	}
}

func TestBInitializationCreatesStateWithBacktickQuoting(t *testing.T) {
	db, mock := mockDB(t)
	expectMetadata(mock, "B", 0)
	expectVersionTableForMode(mock, "B", false)
	d, err := WithInstance(db, nil)
	if err != nil {
		t.Fatal(err)
	}
	mock.ExpectClose()
	if err := d.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestBVersionReadsAndWritesUseBacktickQuoting(t *testing.T) {
	g, mock := initializedDriverWithMode(t, "B")
	mock.ExpectBegin()
	mock.ExpectExec(regexp.QuoteMeta("DELETE FROM `app`.`schema_migrations`")).WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectExec(regexp.QuoteMeta("INSERT INTO `app`.`schema_migrations` (`version`, `dirty`) VALUES ($1, $2)")).
		WithArgs(7, 1).WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectCommit()
	if err := g.SetVersion(7, true); err != nil {
		t.Fatal(err)
	}
	mock.ExpectQuery(regexp.QuoteMeta("SELECT `version`, `dirty` FROM `app`.`schema_migrations`")).
		WillReturnRows(versionRows().AddRow(7, 0))
	if version, dirty, err := g.Version(); err != nil || version != 7 || dirty {
		t.Fatalf("version = %d %v %v", version, dirty, err)
	}
}

func TestBRunExecutesWholeBacktickScriptAndKeepsTransactionGuard(t *testing.T) {
	g, mock := initializedDriverWithMode(t, "B")
	script := "CREATE TABLE `items` (`id` int); INSERT INTO `items` VALUES (1);"
	expectRunForMode(mock, "B", regexp.QuoteMeta(script)).WillReturnResult(sqlmock.NewResult(0, 0))
	expectIdleProbe(mock)
	if err := g.Run(strings.NewReader(script)); err != nil {
		t.Fatal(err)
	}
	expectScriptSettingsForMode(mock, "B")
	if err := g.Run(strings.NewReader("COPY `items` FROM STDIN;")); err == nil {
		t.Fatal("accepted COPY protocol in B mode")
	}
}

func TestBDropQuotesNamesAndConstraintsWithBackticks(t *testing.T) {
	g, mock := initializedDriverWithMode(t, "B")
	mock.ExpectQuery(`SELECT 'pg_catalog.pg_class'::regclass::oid::bigint`).WithArgs(int64(42)).
		WillReturnRows(emptyObjects().AddRow(1259, 1, "t`x", "TABLE", "").AddRow(1259, 2, "child", "TABLE", ""))
	mock.ExpectQuery(`SELECT c.tableoid::bigint`).WithArgs(int64(42)).
		WillReturnRows(foreignKeyRow(2606, 3, "child", "parent`fk"))
	mock.ExpectQuery(`WITH RECURSIVE scoped`).WithArgs(int64(42)).WillReturnRows(emptyDependencies())
	mock.ExpectExec(regexp.QuoteMeta("ALTER TABLE `app`.`child` DROP CONSTRAINT U&\"parent`fk\" RESTRICT")).WillReturnResult(sqlmock.NewResult(0, 0))
	mock.ExpectExec(regexp.QuoteMeta("DROP TABLE `app`.U&\"t`x\" RESTRICT")).WillReturnResult(sqlmock.NewResult(0, 0))
	mock.ExpectExec(regexp.QuoteMeta("DROP TABLE `app`.`child` RESTRICT")).WillReturnResult(sqlmock.NewResult(0, 0))
	if err := g.Drop(); err != nil {
		t.Fatal(err)
	}
}

func TestBQuoteIdentifierUsesUnicodeFormForBackticks(t *testing.T) {
	for _, tc := range []struct{ name, want string }{
		{"simple", "`simple`"},
		{"t`x", "U&\"t`x\""},
		{"a`b\"c\\d", "U&\"a`b\"\"c\\\\d\""},
	} {
		if got := quoteIdentifier("B", tc.name); got != tc.want {
			t.Errorf("quoteIdentifier(B, %q) = %q, want %q", tc.name, got, tc.want)
		}
	}
	if got := quoteIdentifier("PG", "t`x\"y"); got != "\"t`x\"\"y\"" {
		t.Errorf("PG quoteIdentifier = %q", got)
	}
}

func TestBRoutineIdentityArgumentsRewriteBackticks(t *testing.T) {
	for _, tc := range []struct{ input, want string }{
		{"integer", "integer"},
		{"`mix``type`", "U&\"mix`type\""},
		{"`sch`.`mix``type`[]", "`sch`.U&\"mix`type\"[]"},
		{"character varying(10)", "character varying(10)"},
	} {
		got, err := rewriteBIdentityArguments(tc.input)
		if err != nil || got != tc.want {
			t.Errorf("rewriteBIdentityArguments(%q) = %q, %v; want %q", tc.input, got, err, tc.want)
		}
	}
	if _, err := rewriteBIdentityArguments("`unterminated"); err == nil {
		t.Error("accepted unterminated backtick identifier")
	}
}
