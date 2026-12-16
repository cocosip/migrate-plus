package acceptance

import (
	"strings"
	"testing"
	"time"
)

func TestNativeKingbaseDSNRejectsUnsafeOptionsAndPinsConnectTimeout(t *testing.T) {
	for _, raw := range []string{
		"postgres://u:p@host:54321/db",
		"kingbase://u:p@host:54321/db?x-migrations-table=other",
		"kingbase://u:p@host:54321/db?user=other",
		"kingbase://u:p@host:54321/db?password=other",
		"kingbase://u:p@host:54321/db?target_session_attrs=read-only",
	} {
		if _, err := nativeDSN(Target{Driver: driverKingbase}, raw, 3*time.Second); err == nil {
			t.Fatalf("accepted unsafe KingbaseES native DSN %q", raw)
		}
	}
	got, err := nativeDSN(Target{Driver: driverKingbase}, "kingbase://u:p%23x@host:54321/db?sslmode=require", 3*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(got, "kingbase://u:p%23x@host:54321/db?") || !strings.Contains(got, "connect_timeout=3") {
		t.Fatalf("invalid KingbaseES native DSN %q", got)
	}
}

func TestNativeKingbaseIdentityRejectsSystemAccount(t *testing.T) {
	c := &connection{target: Target{Driver: driverKingbase, Mode: modePG, Schema: nativeTestSchema}}
	base := serverInfo{Product: driverKingbase, Version: "KingbaseES V009R001C010", Mode: modePG, Schema: nativeTestSchema, Database: "tests", User: "worker"}
	if err := c.validateIdentity(base, false); err != nil {
		t.Fatal(err)
	}
	base.User = "SYSTEM"
	if err := c.validateIdentity(base, false); err == nil {
		t.Fatal("system administrator accepted")
	}
}

func TestKingbaseMetadataShapeAndGeneratedTypeNames(t *testing.T) {
	for _, tc := range []struct {
		name                     string
		length, precision, scale int64
	}{
		{"character varying(200 char)", 200, 0, 0},
		{"character(4 char)", 4, 0, 0},
		{"numeric(20,4)", 0, 20, 4},
		{"number(38,4)", 0, 38, 4},
		{"integer", 0, 0, 0},
	} {
		length, precision, scale := kingbaseTypeShape(tc.name)
		if length != tc.length || precision != tc.precision || scale != tc.scale {
			t.Errorf("%s shape=%d/%d/%d, want %d/%d/%d", tc.name, length, precision, scale, tc.length, tc.precision, tc.scale)
		}
	}
	if !nativeTypeMatches("ENUM('first','second')", "Enum_850701144503891439") {
		t.Error("generated MySQL-mode Enum type not matched to ENUM declaration")
	}
	if !nativeTypeMatches("SET('a','b')", "Set_850701144503891439") {
		t.Error("generated MySQL-mode Set type not matched to SET declaration")
	}
}
