package acceptance

import (
	"encoding/hex"
	"strings"
)

const (
	nativeTypeBit        = "BIT"
	nativeTypeBlob       = "BLOB"
	nativeTypeText       = "TEXT"
	nativeTypeGeometry   = "GEOMETRY"
	nativeTypeStructured = "structured"
	dropNativeType       = "DROP TYPE mp_native_type;"
	charPaddedExpected   = "x-padded"
)

func openGaussB(p profile) bool {
	return p.Driver == driverOpenGauss && p.Mode == modeB
}

// Values are SQL literals and observer expressions, never float64 conversions.
func nativeTypes(p profile) []typeCase {
	var cases []typeCase
	add := func(id, name, ddl, insert, update, expression, expected, updated string) {
		cases = append(cases, typeCase{ID: id, Name: name, DDL: ddl, Insert: insert, Update: update, Query: "SELECT " + expression + " AS value FROM mp_type WHERE id=1", Expected: expected, Updated: updated})
	}
	conditional := func(id, name, reason string) { cases = append(cases, typeCase{ID: id, Name: name, Reason: reason}) }
	kingbaseOracle := p.Driver == driverKingbase && p.Mode == driverOracle
	cast := numericText(p)
	integer := typeBigInt
	if p.Family == driverOracle {
		integer = typeNumber19
	}
	add("integer.above-2p53", integer, integer, "9007199254740993", "-9007199254740993", cast, "9007199254740993", "-9007199254740993")
	add("integer.zero-negative", integer, integer, "0", "-1", cast, "0", "-1")
	if p.Family == driverOracle {
		add("integer.number-19", typeNumber19, typeNumber19, "-9223372036854775808", "9223372036854775807", cast, "-9223372036854775808", "9223372036854775807")
	} else {
		for _, width := range []struct{ id, ddl, min, max string }{{"smallint", typeSmallInt, "-32768", "32767"}, {"int", typeInteger, "-2147483648", "2147483647"}, {"bigint", typeBigInt, "-9223372036854775808", "9223372036854775807"}} {
			add("integer."+width.id, width.ddl, width.ddl, width.min, width.max, cast, width.min, width.max)
		}
	}
	decimal := "DECIMAL(38,4)"
	decimalRead := cast
	if p.Family == driverOracle && !kingbaseOracle {
		decimal = "NUMBER(38,4)"
		decimalRead = "TO_CHAR(v,'FM" + strings.Repeat("9", 33) + "0D0000','NLS_NUMERIC_CHARACTERS = ''.,''')"
		if p.Driver == driverOceanBase {
			decimalRead = "TO_CHAR(v,'FM" + strings.Repeat("9", 33) + "0D0000')"
		}
	}
	if p.Family == driverDM {
		decimalRead = "TO_CHAR(v,'FM" + strings.Repeat("9", 33) + "0.0000')"
	}
	add("numeric.precision-38", decimal, decimal, "1234567890123456789012345678901234.5678", "-1234567890123456789012345678901234.5678", decimalRead, "1234567890123456789012345678901234.5678", "-1234567890123456789012345678901234.5678")
	add("numeric.scale-zero", decimal, decimal, "0.0000", "-1.2300", decimalRead, "0.0000", "-1.2300")
	floatNames := []string{typeReal, typeDoublePrecision}
	if p.Family == driverOracle {
		floatNames = []string{typeFloat, "BINARY_FLOAT", "BINARY_DOUBLE"}
	}
	for _, name := range floatNames {
		add("float."+typeID(name), name, name, "-1.5", "0.25", "CASE WHEN v=-1.5 THEN '-1.5' WHEN v=0.25 THEN '0.25' ELSE 'MISMATCH' END", "-1.5", "0.25")
	}
	boolean := typeBoolean
	if p.Family == driverOracle && !kingbaseOracle {
		conditional("boolean.native", typeBoolean, "Requires a declared server version supporting SQL BOOLEAN; Oracle 23c+ availability is unresolved for this target")
	} else {
		if p.Family == driverDM || p.Family == modeMySQL {
			boolean = nativeTypeBit
		}
		insert, update, expression := "FALSE", "TRUE", "CASE WHEN v THEN 'true' ELSE 'false' END"
		if boolean == nativeTypeBit {
			insert, update, expression = "0", "1", "CASE WHEN v=1 THEN 'true' ELSE 'false' END"
		}
		add("boolean.native", boolean, boolean, insert, update, expression, "false", "true")
	}
	varchar := "VARCHAR(200)"
	if p.Family == driverOracle {
		varchar = "VARCHAR2(200 CHAR)"
	}
	if p.Driver == driverDM && p.Mode == driverOracle {
		varchar = "VARCHAR2(200)"
	}
	add("text.unicode", varchar, varchar, "'中文𐐷''\n;'", "'更新𐐷'", "v", "中文𐐷'\n;", "更新𐐷")
	add("text.null", varchar, varchar, sqlNull, "'value'", "COALESCE(v,'<NULL>')", nullValue, "value")
	emptyRead := "CASE WHEN v IS NULL THEN '<NULL>' WHEN LENGTH(v)=0 THEN '<EMPTY>' ELSE v END"
	if p.Family == driverDM {
		// DM LENGTH('') is NULL even when native mode preserves the empty string.
		emptyRead = "CASE WHEN v IS NULL THEN '<NULL>' WHEN v='' THEN '<EMPTY>' ELSE v END"
	}
	add("text.empty", varchar, varchar, "''", "'x'", emptyRead, emptyText(p), "x")
	add("text.length-boundary", "VARCHAR(4)", "VARCHAR(4)", "'abcd'", "'wxyz'", "v", "abcd", "wxyz")
	charLength, charExpected := charPaddingSemantics(p)
	add("text.char-padding", "CHAR(4)", "CHAR(4)", "'x'", "'abcd'", "CASE WHEN "+charLength+" AND v=CAST('x' AS CHAR(4)) THEN '"+charExpected+"' WHEN LENGTH(v)=4 AND v='abcd' THEN 'abcd' ELSE 'MISMATCH' END", charExpected, "abcd")
	switch p.Family {
	case modePG, modeSQLServer:
		pgTypes(&cases, add, conditional, p)
	case modeMySQL:
		mysqlTypes(&cases, add, conditional, p)
	case driverOracle:
		oracleTypes(&cases, add, conditional, p)
	default:
		dmTypes(add, conditional, p)
	}
	conditional("float.special-values", "NaN/Infinity", "Native availability and canonical readback must be declared for the exact server version; finite cases do not imply special-value support")
	if p.Mode == modeA {
		for _, name := range []string{typeNumber, typeVarchar2, typeNVarchar2, "RAW", typeClob, nativeTypeBlob, "BINARY_INTEGER", "SIMPLE_INTEGER"} {
			conditional("structured.a-alias-"+typeID(name), name, "A-mode Oracle alias availability and exact semantics require this product/version's native catalog contract")
		}
	}
	addLargeAndBinary(p, add)
	backslash, updateBackslash := backslashLiterals(p)
	add("text.backslash", varchar, varchar, backslash, updateBackslash, "v", "\\a", "\\b")
	cases = appendNullCases(cases, p)
	declareMetadataAliases(p, cases)
	return cases
}

func charPaddingSemantics(p profile) (length, expected string) {
	// openGauss B retrieves a short CHAR value without right-padding and LENGTH counts stored characters.
	if openGaussB(p) {
		return "LENGTH(v)=1", "x-unpadded"
	}
	switch p.Family {
	case modePG:
		return "OCTET_LENGTH(v)=4", charPaddedExpected
	case modeMySQL:
		return "LENGTH(v)=1", charPaddedExpected
	default:
		return "LENGTH(v)=4", charPaddedExpected
	}
}

func backslashLiterals(p profile) (string, string) {
	// openGauss B treats || as logical OR; CONCAT is its string concatenation function.
	if openGaussB(p) || p.Family == modeSQLServer {
		return "CONCAT(CHR(92),'a')", "CONCAT(CHR(92),'b')"
	}
	if p.Family == modeMySQL {
		return "CONCAT(CHAR(92),'a')", "CONCAT(CHAR(92),'b')"
	}
	return "CHR(92)||'a'", "CHR(92)||'b'"
}

func compositeReadExpression(p profile) string {
	if openGaussB(p) {
		return "CONCAT(CAST((v).n AS TEXT),':',(v).s)"
	}
	return "CAST((v).n AS TEXT)||':'||(v).s"
}

func appendNullCases(cases []typeCase, p profile) []typeCase {
	// Observe NULL independently for each scalar, without treating it as an empty value.
	count := len(cases)
	for _, c := range cases[:count] {
		if c.Reason != "" || c.Insert == sqlNull || c.ID == "lob.large-unicode" {
			continue
		}
		c.ID += ".null"
		c.Update, c.Updated = c.Insert, c.Expected
		c.Insert, c.Expected = sqlNull, nullValue
		marker := "'<NULL>'"
		if p.Family == driverOracle {
			switch name, _, _ := strings.Cut(c.DDL, "("); name {
			case "NCHAR", typeNVarchar2, "NCLOB":
				marker = "N'<NULL>'"
			}
		}
		c.Query = "SELECT CASE WHEN v IS NULL THEN " + marker + " ELSE (" + c.Query + ") END FROM mp_type WHERE id=1"
		cases = append(cases, c)
	}
	return cases
}

func declareMetadataAliases(p profile, cases []typeCase) {
	for i := range cases {
		c := &cases[i]
		switch {
		case p.Family == modeMySQL && p.Driver != driverKingbase && c.DDL == typeBoolean:
			c.MetadataTypes = []string{"TINYINT"}
		case p.Family == driverDM && c.DDL == typeBoolean:
			c.MetadataTypes = []string{nativeTypeBit, typeBoolean}
		case openGaussB(p) && c.DDL == "TIMESTAMP(6)":
			c.MetadataTypes = []string{"timestamp with time zone"}
		case p.Family == modeMySQL && c.DDL == typeReal:
			c.MetadataTypes = []string{typeFloat, typeDouble}
		case p.Mode == modeA && c.DDL == typeDate:
			c.MetadataTypes = []string{typeDate, typeTimestamp}
		case p.Driver == driverDM && p.Mode == driverOracle && c.DDL == typeDate:
			c.MetadataTypes = []string{typeDate, typeTimestamp}
		case p.Family == driverDM && c.DDL == "NCLOB":
			c.MetadataTypes = []string{nativeTypeText}
		case p.Family == driverDM && c.DDL == "RAW(4)":
			c.MetadataTypes = []string{"VARBINARY"}
		case p.Family == driverDM && c.DDL == "TIMESTAMP(6) WITH TIME ZONE":
			c.MetadataTypes = []string{"DATETIME WITH TIME ZONE"}
		}
		declareKingbaseMetadataAliases(p, c)
	}
}

func declareKingbaseMetadataAliases(p profile, c *typeCase) {
	if p.Driver != driverKingbase {
		return
	}
	switch {
	case p.Mode == driverOracle && c.DDL == typeFloat:
		c.MetadataTypes = []string{typeDoublePrecision}
	case p.Mode == driverOracle && c.DDL == "BINARY_FLOAT":
		c.MetadataTypes = []string{"REAL"}
	case p.Mode == driverOracle && c.DDL == "BINARY_DOUBLE":
		c.MetadataTypes = []string{typeDoublePrecision}
	case p.Mode == driverOracle && c.DDL == "NCHAR(4)":
		c.MetadataTypes = []string{"CHAR(4)"}
	case p.Mode == driverOracle && c.DDL == "NVARCHAR2(40)":
		c.MetadataTypes = []string{"VARCHAR(40)"}
	case p.Mode == modeMySQL && c.DDL == unsignedInt:
		c.MetadataTypes = []string{"uint4"}
	case p.Mode == modeMySQL && c.DDL == unsignedBigInt:
		c.MetadataTypes = []string{"uint8"}
	case p.Mode == modeSQLServer && c.DDL == typeDoublePrecision:
		c.MetadataTypes = []string{"FLOAT"}
	}
}

func numericText(p profile) string {
	if p.Driver == driverKingbase {
		return castVarchar200
	}
	switch p.Family {
	case driverOracle:
		return "TO_CHAR(v)"
	case modeMySQL:
		return mysqlCastChar
	default:
		return castVarchar200
	}
}

func addLargeAndBinary(p profile, add addType) {
	bytes := make([]byte, 256)
	for i := range bytes {
		bytes[i] = byte(i)
	}
	allBytes := strings.ToUpper(hex.EncodeToString(bytes))
	insert, update, binaryType, read := "HEXTORAW('"+allBytes+"')", "HEXTORAW('FF00')", varBinary256, "RAWTOHEX(v)"
	if p.Family == driverOracle {
		binaryType = "RAW(256)"
	}
	if p.Family == modeMySQL {
		insert = "X'" + allBytes + "'"
		update = "X'FF00'"
		read = "HEX(v)"
	}
	if p.Family == modePG {
		binaryType = "BYTEA"
		insert = "decode('" + allBytes + "','hex')"
		update = "decode('ff00','hex')"
		read = "upper(encode(v,'hex'))"
	}
	if p.Family == modeSQLServer {
		binaryType = varBinary256
		insert = "0x" + allBytes
		update = "0xFF00"
		read = "UPPER(CONVERT(VARCHAR(512), v, 2))"
	}
	if p.Driver == driverKingbase && p.Mode == driverOracle {
		binaryType = "BYTEA"
		insert = "decode('" + allBytes + "','hex')"
		update = "decode('ff00','hex')"
		read = "upper(encode(v,'hex'))"
	}
	if p.Driver == driverKingbase && p.Mode == modeMySQL {
		binaryType = varBinary256
		insert = "X'" + allBytes + "'"
		update = "X'FF00'"
		read = "CASE WHEN v=X'" + allBytes + "' THEN '" + allBytes + "' WHEN v=X'FF00' THEN 'FF00' ELSE 'MISMATCH' END"
	}
	add("binary.all-bytes", binaryType, binaryType, insert, update, read, allBytes, "FF00")
	chunk := strings.Repeat("中文𐐷", 100)
	literal := "'" + strings.Repeat(chunk, 120) + "'"
	updatedLiteral := "'" + strings.Repeat("更新𐐷", 12000) + "'"
	lobType := nativeTypeText
	equalInitial, equalUpdated := "v="+literal, "v="+updatedLiteral
	if p.Family == modeMySQL {
		lobType = longText
		equalInitial, equalUpdated = "BINARY v=BINARY "+literal, "BINARY v=BINARY "+updatedLiteral
	}
	if p.Driver == driverKingbase && p.Mode == modeMySQL {
		lobType = longText
		equalInitial, equalUpdated = "v="+literal, "v="+updatedLiteral
	}
	if (p.Family == driverOracle || p.Family == driverDM) && (p.Driver != driverKingbase || p.Mode != driverOracle) {
		lobType = typeClob
		initialChunks, updatedChunks := make([]string, 120), make([]string, 120)
		for i := range initialChunks {
			initialChunks[i] = "TO_CLOB('" + chunk + "')"
			updatedChunks[i] = "TO_CLOB('" + strings.Repeat("更新𐐷", 100) + "')"
		}
		literal, updatedLiteral = strings.Join(initialChunks, "||"), strings.Join(updatedChunks, "||")
		equalInitial, equalUpdated = "DBMS_LOB.COMPARE(v,"+literal+")=0", "DBMS_LOB.COMPARE(v,"+updatedLiteral+")=0"
	}
	add("lob.large-unicode", lobType, lobType, literal, updatedLiteral, "CASE WHEN "+equalInitial+" THEN 'exact-initial' WHEN "+equalUpdated+" THEN 'exact-updated' ELSE 'MISMATCH' END", "exact-initial", "exact-updated")
}

func typeID(name string) string {
	return strings.ToLower(strings.NewReplacer(" ", "-", "_", "-", "(", "-", ")", "", ",", "-").Replace(name))
}

func emptyText(p profile) string {
	if p.Family == driverOracle || (p.Family == driverDM && p.Mode == driverOracle) || p.Mode == modeA {
		return nullValue
	}
	return "<EMPTY>"
}

type addType func(id, name, ddl, insert, update, expression, expected, updated string)
type conditionalType func(id, name, reason string)

func pgTypes(cases *[]typeCase, add addType, conditional conditionalType, p profile) {
	kingbaseSQLServer := p.Driver == driverKingbase && p.Mode == modeSQLServer
	add("numeric.numeric-alias", "NUMERIC(38,4)", "NUMERIC(38,4)", "1.2300", "-2.3400", "CAST(v AS VARCHAR(100))", "1.2300", "-2.3400")
	add("lob.text", nativeTypeText, nativeTypeText, "'中文 text'", "'更新 text'", "v", "中文 text", "更新 text")
	add("binary.zero-ff", "BYTEA", "BYTEA", "decode('00ff0100','hex')", "decode('ff0001ff','hex')", "upper(encode(v,'hex'))", "00FF0100", "FF0001FF")
	emptyBinary := "decode('','hex')"
	if p.Driver == driverOpenGauss && p.Mode == modeA {
		// A mode treats '' as NULL; substring(..., 1, 0) yields a non-null zero-length bytea.
		emptyBinary = "substring(decode('00','hex') from 1 for 0)"
	}
	add("binary.empty-null", "BYTEA", "BYTEA", emptyBinary, sqlNull, "CASE WHEN v IS NULL THEN '<NULL>' ELSE CAST(octet_length(v) AS VARCHAR(20)) END", "0", nullValue)
	dateInsert, dateUpdate, dateRead := "DATE '2000-02-29'", "DATE '1969-12-31'", "to_char(v,'YYYY-MM-DD')"
	timeInsert, timeUpdate, timeRead := "TIME '23:59:59.123456'", "TIME '00:00:00.000001'", "to_char(v,'HH24:MI:SS.US')"
	timestampInsert, timestampUpdate, timestampRead := "TIMESTAMP '2000-02-29 23:59:59.123456'", "TIMESTAMP '1969-12-31 00:00:00.000001'", "to_char(v,'YYYY-MM-DD HH24:MI:SS.US')"
	tzInsert, tzUpdate, tzRead := "TIMESTAMP WITH TIME ZONE '2000-02-29 23:59:59.123456+08:00'", "TIMESTAMP WITH TIME ZONE '1969-12-31 00:00:00.000001-03:00'", "to_char(v AT TIME ZONE 'UTC','YYYY-MM-DD HH24:MI:SS.US')"
	timeTZInsert, timeTZUpdate, timeTZRead := "TIME WITH TIME ZONE '23:59:59.123456+08:00'", "TIME WITH TIME ZONE '00:00:00.000001+00:00'", "CASE WHEN v=TIME WITH TIME ZONE '23:59:59.123456+08:00' THEN 'offset-8' WHEN v=TIME WITH TIME ZONE '00:00:00.000001+00:00' THEN 'utc' ELSE 'MISMATCH' END"
	if kingbaseSQLServer {
		dateInsert, dateUpdate, dateRead = "CAST('2000-02-29' AS DATE)", "CAST('1969-12-31' AS DATE)", "CAST(v AS VARCHAR(20))"
		timeInsert, timeUpdate, timeRead = "CAST('23:59:59.123456' AS TIME(6))", "CAST('00:00:00.000001' AS TIME(6))", "LEFT(CAST(v AS VARCHAR(30)),15)"
		timestampInsert, timestampUpdate, timestampRead = "CAST('2000-02-29 23:59:59.123456' AS TIMESTAMP(6))", "CAST('1969-12-31 00:00:00.000001' AS TIMESTAMP(6))", "CAST(v AS VARCHAR(40))"
		tzInsert, tzUpdate, tzRead = "CAST('2000-02-29 23:59:59.123456 +08:00' AS TIMESTAMP WITH TIME ZONE)", "CAST('1969-12-31 00:00:00.000001 -03:00' AS TIMESTAMP WITH TIME ZONE)", "CAST(v AT TIME ZONE 'UTC' AS VARCHAR(40))"
		timeTZInsert, timeTZUpdate = "CAST('23:59:59.123456+08:00' AS TIME(6) WITH TIME ZONE)", "CAST('00:00:00.000001+00:00' AS TIME(6) WITH TIME ZONE)"
		timeTZRead = "CASE WHEN v=CAST('23:59:59.123456+08:00' AS TIME(6) WITH TIME ZONE) THEN 'offset-8' WHEN v=CAST('00:00:00.000001+00:00' AS TIME(6) WITH TIME ZONE) THEN 'utc' ELSE 'MISMATCH' END"
	}
	add("temporal.date", typeDate, typeDate, dateInsert, dateUpdate, dateRead, "2000-02-29", "1969-12-31")
	add("temporal.time", "TIME(6)", "TIME(6)", timeInsert, timeUpdate, timeRead, "23:59:59.123456", "00:00:00.000001")
	add("temporal.timestamp", "TIMESTAMP(6)", "TIMESTAMP(6)", timestampInsert, timestampUpdate, timestampRead, "2000-02-29 23:59:59.123456", "1969-12-31 00:00:00.000001")
	add("timezone.timestamp", "TIMESTAMP(6) WITH TIME ZONE", "TIMESTAMP(6) WITH TIME ZONE", tzInsert, tzUpdate, tzRead, "2000-02-29 15:59:59.123456", "1969-12-31 03:00:00.000001")
	add("timezone.time", "TIME(6) WITH TIME ZONE", "TIME(6) WITH TIME ZONE", timeTZInsert, timeTZUpdate, timeTZRead, "offset-8", "utc")
	if kingbaseSQLServer {
		conditional("interval.native", "INTERVAL", "KingbaseES SQL Server compatibility has no native INTERVAL column type or literal")
	} else {
		add("interval.native", "INTERVAL", "INTERVAL", "INTERVAL '-1 day 02:03:04.123456'", "INTERVAL '0 seconds'", "CASE WHEN v=INTERVAL '-1 day 02:03:04.123456' THEN 'negative-fractional' WHEN v=INTERVAL '0 seconds' THEN 'zero' ELSE 'MISMATCH' END", "negative-fractional", "zero")
	}
	add("structured.json", "JSON", "JSON", "'{\"n\":123,\"s\":\"中文\"}'", "'{\"n\":456,\"s\":null}'", "CAST(v->>'n' AS VARCHAR(10))", "123", "456")
	add("structured.jsonb", "JSONB", "JSONB", "'{\"a\":1,\"b\":2}'", "'{\"b\":3,\"a\":1}'", "CASE WHEN v='{\"b\":2,\"a\":1}'::jsonb THEN 'equal-2' WHEN v='{\"a\":1,\"b\":3}'::jsonb THEN 'equal-3' ELSE 'MISMATCH' END", "equal-2", "equal-3")
	add("structured.xml", "XML", "XML", "XMLPARSE(DOCUMENT '<r>中文</r>')", "XMLPARSE(DOCUMENT '<r>updated</r>')", "XMLSERIALIZE(DOCUMENT v AS TEXT)", "<r>中文</r>", "<r>updated</r>")
	add("structured.uuid", "UUID", "UUID", "'00112233-4455-6677-8899-aabbccddeeff'", "'ffffffff-ffff-ffff-ffff-ffffffffffff'", "CAST(v AS VARCHAR(36))", "00112233-4455-6677-8899-aabbccddeeff", "ffffffff-ffff-ffff-ffff-ffffffffffff")
	if kingbaseSQLServer {
		conditional("structured.array", "INTEGER[]", "KingbaseES SQL Server compatibility rejects PostgreSQL array type and literal syntax")
	} else {
		add("structured.array", "INTEGER[]", "INTEGER[]", "ARRAY[1,NULL,3]", "ARRAY[-1,0,4]", "CAST(v AS TEXT)", "{1,NULL,3}", "{-1,0,4}")
	}
	add("structured.enum", "mp_native_enum", "mp_native_enum", "'first'", "'second'", "CAST(v AS TEXT)", "first", "second")
	(*cases)[len(*cases)-1].Setup = "CREATE TYPE mp_native_enum AS ENUM ('first','second');"
	(*cases)[len(*cases)-1].Teardown = "DROP TYPE mp_native_enum;"
	add("structured.domain", "mp_native_domain", "mp_native_domain", "1", "2", "CAST(v AS TEXT)", "1", "2")
	(*cases)[len(*cases)-1].Setup = "CREATE DOMAIN mp_native_domain AS INTEGER CHECK(VALUE>0);"
	(*cases)[len(*cases)-1].Teardown = "DROP DOMAIN mp_native_domain;"
	if p.Driver == driverOpenGauss {
		// openGauss rejects DROP DOMAIN (0A000); DROP TYPE removes domains in A, B, C, D and PG modes.
		(*cases)[len(*cases)-1].Teardown = "DROP TYPE mp_native_domain;"
	}
	add("structured.composite", "mp_native_type", "mp_native_type", "ROW(1,'first')::mp_native_type", "ROW(2,'second')::mp_native_type", compositeReadExpression(p), "1:first", "2:second")
	(*cases)[len(*cases)-1].Setup = "CREATE TYPE mp_native_type AS (n INTEGER,s VARCHAR(20));"
	(*cases)[len(*cases)-1].Teardown = dropNativeType
	for _, name := range []string{"BINARY", "VARBINARY", nativeTypeBlob, typeClob, typeNVarchar2, "MONEY", "HSTORE", nativeTypeGeometry, "GEOGRAPHY", "TSVECTOR", "TSQUERY", "OID", "NAME", "CIDR", "INET", "MACADDR", nativeTypeBit, "BIT VARYING"} {
		conditional("structured.native-"+typeID(name), name, "Requires declared native product/version or installed extension catalog and a precise scalar/DDL contract")
	}
}

func mysqlTypes(_ *[]typeCase, add addType, conditional conditionalType, p profile) {
	kingbase := p.Driver == driverKingbase
	cast := mysqlCastChar
	if kingbase {
		// KingbaseES MySQL compatibility treats bare CHAR as CHAR(1).
		cast = castVarchar200
	}
	for _, width := range []struct{ name, min, max string }{
		{"TINYINT", "-128", "127"}, {"MEDIUMINT", "-8388608", "8388607"},
		{"TINYINT UNSIGNED", "0", "255"}, {"SMALLINT UNSIGNED", "0", "65535"}, {"MEDIUMINT UNSIGNED", "0", "16777215"}, {unsignedInt, "0", "4294967295"}, {unsignedBigInt, "0", "18446744073709551615"},
	} {
		id := "integer." + typeID(width.name)
		if kingbase && width.name != unsignedInt && width.name != unsignedBigInt && strings.HasSuffix(width.name, "UNSIGNED") {
			conditional(id, width.name, "KingbaseES MySQL compatibility does not implement this unsigned integer width")
			continue
		}
		add(id, width.name, width.name, width.min, width.max, cast, width.min, width.max)
	}
	add("numeric.precision-65", "DECIMAL(65,4)", "DECIMAL(65,4)", "1234567890123456789012345678901234567890123456789012345678901.2300", "-1234567890123456789012345678901234567890123456789012345678901.2300", cast, "1234567890123456789012345678901234567890123456789012345678901.2300", "-1234567890123456789012345678901234567890123456789012345678901.2300")
	booleanExpr := "CASE WHEN v=1 THEN 'true' ELSE 'false' END"
	if kingbase {
		booleanExpr = "CASE WHEN v THEN 'true' ELSE 'false' END"
	}
	add("boolean.boolean-alias", typeBoolean, typeBoolean, "FALSE", "TRUE", booleanExpr, "false", "true")
	bitExpr := "CAST(v+0 AS CHAR)"
	if kingbase {
		bitExpr = "CAST(v+0 AS VARCHAR(20))"
	}
	add("boolean.bit-eight", "BIT(8)", "BIT(8)", "b'00000000'", "b'11111111'", bitExpr, "0", "255")
	for _, name := range []string{"TINYTEXT", nativeTypeText, "MEDIUMTEXT", longText} {
		add("lob."+typeID(name), name, name, "'中文 LOB'", "'更新 LOB'", "v", "中文 LOB", "更新 LOB")
	}
	for _, name := range []string{"BINARY(4)", "VARBINARY(4)", "TINYBLOB", nativeTypeBlob, "MEDIUMBLOB", "LONGBLOB"} {
		id := "binary." + typeID(name)
		if kingbase && strings.Contains(name, "BLOB") {
			conditional(id, name, "KingbaseES MySQL compatibility BLOB-family columns do not accept X'..' binary literals directly; exact binary round-trip remains unverified")
			continue
		}
		read := "HEX(v)"
		if kingbase {
			read = "CASE WHEN v=X'00FF0100' THEN '00FF0100' WHEN v=X'FF0001FF' THEN 'FF0001FF' ELSE 'MISMATCH' END"
		}
		add(id, name, name, "X'00FF0100'", "X'FF0001FF'", read, "00FF0100", "FF0001FF")
	}
	if kingbase {
		add("binary.zero-ff", "VARBINARY(4)", "VARBINARY(4)", "X'00FF0100'", "X'FF0001FF'", "CASE WHEN v=X'00FF0100' THEN '00FF0100' WHEN v=X'FF0001FF' THEN 'FF0001FF' ELSE 'MISMATCH' END", "00FF0100", "FF0001FF")
		add("binary.empty-null", "VARBINARY(4)", "VARBINARY(4)", "X''", sqlNull, "CASE WHEN v IS NULL THEN '<NULL>' WHEN v=X'' THEN '0' ELSE 'MISMATCH' END", "0", nullValue)
	} else {
		add("binary.zero-ff", "VARBINARY(4)", "VARBINARY(4)", "X'00FF0100'", "X'FF0001FF'", "HEX(v)", "00FF0100", "FF0001FF")
		add("binary.empty-null", "VARBINARY(4)", "VARBINARY(4)", "X''", sqlNull, "CASE WHEN v IS NULL THEN '<NULL>' ELSE CAST(OCTET_LENGTH(v) AS CHAR) END", "0", nullValue)
	}
	add("temporal.date", typeDate, typeDate, "'2000-02-29'", "'1969-12-31'", "DATE_FORMAT(v,'%Y-%m-%d')", "2000-02-29", "1969-12-31")
	add("temporal.time", "TIME(6)", "TIME(6)", "'-12:34:56.123456'", "'00:00:00.000001'", cast, "-12:34:56.123456", "00:00:00.000001")
	add("temporal.datetime", "DATETIME(6)", "DATETIME(6)", "'2000-02-29 23:59:59.123456'", "'1969-12-31 00:00:00.000001'", "DATE_FORMAT(v,'%Y-%m-%d %H:%i:%s.%f')", "2000-02-29 23:59:59.123456", "1969-12-31 00:00:00.000001")
	add("temporal.year", "YEAR", "YEAR", "1901", "2155", cast, "1901", "2155")
	add("timezone.timestamp", "TIMESTAMP(6)", "TIMESTAMP(6)", "'2000-02-29 23:59:59.123456'", "'2001-01-01 00:00:00.000001'", "DATE_FORMAT(v,'%Y-%m-%d %H:%i:%s.%f')", "2000-02-29 23:59:59.123456", "2001-01-01 00:00:00.000001")
	conditional("timezone.timestamp-utc", "TIMESTAMP UTC instant", "Requires controlled migration and independent observer session time_zone values; wall-clock readback alone cannot verify UTC conversion")
	conditional("interval.native", "INTERVAL column", "MySQL-family INTERVAL is an expression unit, not a native storable column type; no column migration applies")
	jsonExpr := "JSON_UNQUOTE(JSON_EXTRACT(v,'$.n'))"
	if kingbase {
		jsonExpr = "JSON_VALUE(v,'$.n')"
	}
	add("structured.json", "JSON", "JSON", "'{\"n\":123,\"s\":\"中文\"}'", "'{\"n\":456,\"s\":null}'", jsonExpr, "123", "456")
	add("structured.enum", "ENUM", "ENUM('first','second')", "'first'", "'second'", cast, "first", "second")
	add("structured.set", "SET", "SET('a','b','c')", "'b,a'", "'c,a'", cast, "a,b", "a,c")
	for _, name := range []string{nativeTypeGeometry, "POINT", "LINESTRING", "POLYGON", "MULTIPOINT", "MULTILINESTRING", "MULTIPOLYGON", "GEOMETRYCOLLECTION"} {
		conditional("structured."+typeID(name), name, "OceanBase spatial-type availability and native canonical readback require the declared server version's feature catalog")
	}
}

func oracleTypes(cases *[]typeCase, add addType, conditional conditionalType, p profile) {
	kingbase := p.Driver == driverKingbase
	for _, name := range []string{"NCHAR(4)", "NVARCHAR2(40)"} {
		add("text."+typeID(name), name, name, "N'中文'", "N'更新'", "TRIM(v)", "中文", "更新")
	}
	if kingbase {
		add("binary.zero-ff", "BYTEA", "BYTEA", "decode('00FF0100','hex')", "decode('FF0001FF','hex')", "upper(encode(v,'hex'))", "00FF0100", "FF0001FF")
		add("binary.raw-null", "BYTEA", "BYTEA", sqlNull, "decode('00','hex')", "COALESCE(upper(encode(v,'hex')),'<NULL>')", nullValue, "00")
		conditional("binary.blob", nativeTypeBlob, "KingbaseES Oracle compatibility does not provide TO_BLOB/DBMS_LOB; BLOB column coverage remains unverified")
		add("lob.clob", typeClob, typeClob, "TO_CLOB('中文 LOB')", "TO_CLOB('更新 LOB')", castVarchar200, "中文 LOB", "更新 LOB")
		add("lob.nclob", "NCLOB", "NCLOB", "'中文 LOB'", "'更新 LOB'", castVarchar200, "中文 LOB", "更新 LOB")
	} else {
		add("binary.zero-ff", "RAW(4)", "RAW(4)", "HEXTORAW('00FF0100')", "HEXTORAW('FF0001FF')", "RAWTOHEX(v)", "00FF0100", "FF0001FF")
		add("binary.raw-null", "RAW(4)", "RAW(4)", sqlNull, "HEXTORAW('00')", "COALESCE(RAWTOHEX(v),'<NULL>')", nullValue, "00")
		add("binary.blob", nativeTypeBlob, nativeTypeBlob, "TO_BLOB(HEXTORAW('00FF0100'))", "TO_BLOB(HEXTORAW('FF0001FF'))", "RAWTOHEX(DBMS_LOB.SUBSTR(v,4,1))", "00FF0100", "FF0001FF")
		add("lob.clob", typeClob, typeClob, "TO_CLOB('中文 LOB')", "TO_CLOB('更新 LOB')", "DBMS_LOB.SUBSTR(v,100,1)", "中文 LOB", "更新 LOB")
		if p.Driver == driverOceanBase {
			conditional("lob.nclob", "NCLOB", "OceanBase Oracle compatibility reports OBE-00902 invalid datatype for NCLOB; CLOB coverage is separate")
		} else {
			add("lob.nclob", "NCLOB", "NCLOB", "TO_NCLOB(N'中文 LOB')", "TO_NCLOB(N'更新 LOB')", "DBMS_LOB.SUBSTR(v,100,1)", "中文 LOB", "更新 LOB")
		}
	}
	add("temporal.date", typeDate, typeDate, "TO_DATE('2000-02-29 23:59:59','YYYY-MM-DD HH24:MI:SS')", "TO_DATE('1969-12-31 00:00:01','YYYY-MM-DD HH24:MI:SS')", "TO_CHAR(v,'YYYY-MM-DD HH24:MI:SS')", "2000-02-29 23:59:59", "1969-12-31 00:00:01")
	for _, precision := range []string{"0", "3", "6", "9"} {
		if kingbase && precision == "9" {
			conditional("temporal.timestamp-"+precision, "TIMESTAMP("+precision+")", "KingbaseES Oracle compatibility caps TIMESTAMP fractional precision at microseconds")
			continue
		}
		fraction := strings.Repeat("1", int(precision[0]-'0'))
		suffix := ""
		format := "YYYY-MM-DD HH24:MI:SS"
		if fraction != "" {
			suffix = "." + fraction
			format += ".FF" + precision
		}
		add("temporal.timestamp-"+precision, "TIMESTAMP("+precision+")", "TIMESTAMP("+precision+")", "TIMESTAMP '2000-02-29 23:59:59"+suffix+"'", "TIMESTAMP '1969-12-31 00:00:00"+suffix+"'", "TO_CHAR(v,'"+format+"')", "2000-02-29 23:59:59"+suffix, "1969-12-31 00:00:00"+suffix)
	}
	timezoneRead := "TO_CHAR(SYS_EXTRACT_UTC(v),'YYYY-MM-DD HH24:MI:SS.FF6')"
	if kingbase {
		timezoneRead = "CAST(v AT TIME ZONE 'UTC' AS VARCHAR(40))"
	}
	tzInsert := "TO_TIMESTAMP_TZ('2000-02-29 23:59:59.123456 +08:00','YYYY-MM-DD HH24:MI:SS.FF6 TZH:TZM')"
	tzUpdate := "TO_TIMESTAMP_TZ('1969-12-31 00:00:00.000001 -03:00','YYYY-MM-DD HH24:MI:SS.FF6 TZH:TZM')"
	tzUpdated := "1969-12-31 03:00:00.000001"
	if kingbase {
		// KingbaseES Oracle compatibility interprets negative TZH signs differently;
		// use a positive-offset update to assert UTC conversion without encoding that quirk.
		tzUpdate = "TO_TIMESTAMP_TZ('1969-12-31 00:00:00.000001 +03:00','YYYY-MM-DD HH24:MI:SS.FF6 TZH:TZM')"
		tzUpdated = "1969-12-30 21:00:00.000001"
	}
	add("timezone.timestamp", "TIMESTAMP(6) WITH TIME ZONE", "TIMESTAMP(6) WITH TIME ZONE", tzInsert, tzUpdate, timezoneRead, "2000-02-29 15:59:59.123456", tzUpdated)
	conditional("timezone.local-timestamp", "TIMESTAMP WITH LOCAL TIME ZONE", "Requires explicit controlled migration/observer time zones and native DBTIMEZONE contract")
	add("interval.year-month", "INTERVAL YEAR(4) TO MONTH", "INTERVAL YEAR(4) TO MONTH", "INTERVAL '-1234-11' YEAR(4) TO MONTH", "INTERVAL '0-0' YEAR TO MONTH", "CASE WHEN v=INTERVAL '-1234-11' YEAR(4) TO MONTH THEN 'negative-1234-11' WHEN v=INTERVAL '0-0' YEAR TO MONTH THEN 'zero' ELSE 'MISMATCH' END", "negative-1234-11", "zero")
	add("interval.day-second", "INTERVAL DAY(4) TO SECOND(6)", "INTERVAL DAY(4) TO SECOND(6)", "INTERVAL '-1234 02:03:04.123456' DAY(4) TO SECOND(6)", "INTERVAL '0 00:00:00' DAY TO SECOND", "CASE WHEN v=INTERVAL '-1234 02:03:04.123456' DAY(4) TO SECOND(6) THEN 'negative-fractional' WHEN v=INTERVAL '0 00:00:00' DAY TO SECOND THEN 'zero' ELSE 'MISMATCH' END", "negative-fractional", "zero")
	if kingbase {
		conditional("structured.object", "mp_native_type", "KingbaseES Oracle mode object types require unquoted procedural DDL unsupported by the migration preflight; not verified")
		conditional("structured.collection", "mp_native_type", "KingbaseES Oracle mode collection types require unquoted procedural DDL unsupported by the migration preflight; not verified")
	} else {
		add("structured.object", "mp_native_type", "mp_native_type", "mp_native_type(1,'first')", "mp_native_type(2,'second')", "'placeholder'", "1:first", "2:second")
		last := &(*cases)[len(*cases)-1]
		last.Setup = "CREATE TYPE mp_native_type AS OBJECT(n NUMBER(10),s VARCHAR2(20));\n/\n"
		last.Teardown = dropNativeType
		last.Query = "SELECT TO_CHAR(t.v.n)||':'||t.v.s FROM mp_type t WHERE id=1"
		add("structured.collection", "mp_native_type", "mp_native_type", "mp_native_type(1,2)", "mp_native_type(3)", "'placeholder'", "2", "1")
		last = &(*cases)[len(*cases)-1]
		last.Setup = "CREATE TYPE mp_native_type AS VARRAY(10) OF NUMBER(10);\n/\n"
		last.Teardown = dropNativeType
		last.Query = "SELECT TO_CHAR(COUNT(*)) FROM mp_type t,TABLE(t.v) n WHERE t.id=1"
	}
	for _, item := range []struct{ id, name, reason string }{
		{"long", "LONG", "Legacy LONG cannot use ordinary scalar SQL expressions for exact observer readback; requires native streaming observer and one-LONG-column restrictions"},
		{"long-raw", "LONG RAW", "Legacy LONG RAW requires native streaming byte observation and restricted column operations"},
		{"bfile", "BFILE", "Requires explicitly configured server DIRECTORY and an external file fixture with read privileges; no external filesystem is assumed"},
		{"rowid", "ROWID", "Requires separately owned referenced heap row and preservation/invalid-reference semantics"},
		{"urowid", "UROWID", "Requires index-organized or native logical-rowid prerequisite and exact version contract"},
		{"json", "JSON", "Requires exact server-version native JSON datatype contract; CLOB containing JSON does not establish native JSON coverage"},
		{"xmltype", "XMLTYPE", "Requires installed native XML support and declared version contract; ordinary CLOB/XML text is not XMLTYPE"},
		{"spatial", "SDO_GEOMETRY", "Requires installed/licensed native spatial feature and version-specific object dependency contract"},
	} {
		conditional("structured."+item.id, item.name, item.reason)
	}
	if p.Driver == driverOceanBase {
		conditional("structured.oracle-feature-catalog", "Oracle-mode object feature catalog", "OceanBase Oracle compatibility does not imply Oracle feature availability; exact version/edition catalog remains unresolved")
	}
}

func dmTypes(add addType, conditional conditionalType, p profile) {
	for _, name := range []string{"NUMERIC(38,4)", "NUMBER(38,4)"} {
		add("numeric."+typeID(name), name, name, "1.2300", "-2.3400", "TO_CHAR(v,'FM9999999999999999999999999999999990.0000')", "1.2300", "-2.3400")
	}
	if p.Mode == modeNative || p.Mode == driverOracle {
		conditional("boolean.boolean-alias", typeBoolean, "DM8 native/Oracle modes reject SQL BOOLEAN with -6119; BIT is tested separately")
	} else {
		add("boolean.boolean-alias", typeBoolean, typeBoolean, "0", "1", "CASE WHEN v=1 THEN 'true' ELSE 'false' END", "false", "true")
	}
	add("binary.zero-ff", "VARBINARY(4)", "VARBINARY(4)", "HEXTORAW('00FF0100')", "HEXTORAW('FF0001FF')", "RAWTOHEX(v)", "00FF0100", "FF0001FF")
	add("binary.binary", "BINARY(4)", "BINARY(4)", "HEXTORAW('00FF0100')", "HEXTORAW('FF0001FF')", "RAWTOHEX(v)", "00FF0100", "FF0001FF")
	add("binary.blob", nativeTypeBlob, nativeTypeBlob, "HEXTORAW('00FF0100')", "HEXTORAW('FF0001FF')", "RAWTOHEX(DBMS_LOB.SUBSTR(v,4,1))", "00FF0100", "FF0001FF")
	add("lob.clob", typeClob, typeClob, "'中文 LOB'", "'更新 LOB'", "DBMS_LOB.SUBSTR(v,100,1)", "中文 LOB", "更新 LOB")
	add("temporal.date", typeDate, typeDate, "DATE '2000-02-29'", "DATE '1969-12-31'", "TO_CHAR(v,'YYYY-MM-DD')", "2000-02-29", "1969-12-31")
	add("temporal.time", "TIME(6)", "TIME(6)", "TIME '23:59:59.123456'", "TIME '00:00:00.000001'", "TO_CHAR(v,'HH24:MI:SS.FF6')", "23:59:59.123456", "00:00:00.000001")
	add("temporal.timestamp", "TIMESTAMP(6)", "TIMESTAMP(6)", "TIMESTAMP '2000-02-29 23:59:59.123456'", "TIMESTAMP '1969-12-31 00:00:00.000001'", "TO_CHAR(v,'YYYY-MM-DD HH24:MI:SS.FF6')", "2000-02-29 23:59:59.123456", "1969-12-31 00:00:00.000001")
	add("text.dm-varchar2", typeVarchar2, "VARCHAR2(40)", "'中文𐐷'", "'更新𐐷'", "v", "中文𐐷", "更新𐐷")
	add("text.dm-nchar", "NCHAR", "NCHAR(4)", "N'中文'", "N'更新'", "TRIM(v)", "中文", "更新")
	add("text.dm-nvarchar2", typeNVarchar2, "NVARCHAR2(40)", "N'中文𐐷'", "N'更新𐐷'", "v", "中文𐐷", "更新𐐷")
	add("lob.dm-nclob", "NCLOB", "NCLOB", "N'中文𐐷 LOB'", "N'更新𐐷 LOB'", "DBMS_LOB.SUBSTR(v,100,1)", "中文𐐷 LOB", "更新𐐷 LOB")
	add("binary.dm-raw", "RAW", "RAW(4)", "HEXTORAW('00FF0100')", "HEXTORAW('FF0001FF')", "RAWTOHEX(v)", "00FF0100", "FF0001FF")
	add("timezone.dm-timestamp-with-time-zone", "TIMESTAMP WITH TIME ZONE", "TIMESTAMP(6) WITH TIME ZONE", "TO_TIMESTAMP_TZ('2000-02-29 23:59:59.123456 +08:00','YYYY-MM-DD HH24:MI:SS.FF6 TZH:TZM')", "TO_TIMESTAMP_TZ('1969-12-31 00:00:00.000001 -03:00','YYYY-MM-DD HH24:MI:SS.FF6 TZH:TZM')", "TO_CHAR(SYS_EXTRACT_UTC(v),'YYYY-MM-DD HH24:MI:SS.FF6')", "2000-02-29 15:59:59.123456", "1969-12-31 03:00:00.000001")
	add("interval.dm-interval-year-to-month", "INTERVAL YEAR TO MONTH", "INTERVAL YEAR(4) TO MONTH", "INTERVAL '-1234-11' YEAR(4) TO MONTH", "INTERVAL '0-0' YEAR TO MONTH", "CASE WHEN v=INTERVAL '-1234-11' YEAR(4) TO MONTH THEN 'negative-1234-11' WHEN v=INTERVAL '0-0' YEAR TO MONTH THEN 'zero' ELSE 'MISMATCH' END", "negative-1234-11", "zero")
	add("interval.dm-interval-day-to-second", "INTERVAL DAY TO SECOND", "INTERVAL DAY(4) TO SECOND(6)", "INTERVAL '-1234 02:03:04.123456' DAY(4) TO SECOND(6)", "INTERVAL '0 00:00:00' DAY TO SECOND", "CASE WHEN v=INTERVAL '-1234 02:03:04.123456' DAY(4) TO SECOND(6) THEN 'negative-fractional' WHEN v=INTERVAL '0 00:00:00' DAY TO SECOND THEN 'zero' ELSE 'MISMATCH' END", "negative-fractional", "zero")
	for _, item := range []struct{ family, name string }{
		{"binary", "LONG RAW"}, {"timezone", "TIMESTAMP WITH LOCAL TIME ZONE"}, {nativeTypeStructured, "JSON"}, {nativeTypeStructured, "JSONB"}, {nativeTypeStructured, "XMLTYPE"}, {nativeTypeStructured, "UUID"}, {nativeTypeStructured, "ARRAY"}, {nativeTypeStructured, "OBJECT"}, {nativeTypeStructured, "CLASS"}, {nativeTypeStructured, "ENUM"}, {nativeTypeStructured, "DOMAIN"}, {nativeTypeStructured, nativeTypeGeometry},
	} {
		conditional(item.family+".dm-"+typeID(item.name), item.name, "Requires DM native catalog/version support in server mode "+p.Mode+"; no corresponding emulated-product syntax is inferred")
	}
}
