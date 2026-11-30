package mysql

import (
	"testing"

	"github.com/alecthomas/assert/v2"
	. "github.com/alecthomas/types/optional"
	"go.jetify.com/typeid"

	"github.com/block/spectre/internal/engine"
	"github.com/block/spectre/internal/protocols/mysql/normaliser"
)

func TestStatementsAreClassifiedByWhatTheyDoToTheConnection(t *testing.T) {
	for name, test := range map[string]struct {
		statement   string
		kind        statementKind
		unsupported string
	}{
		"Select":                {statement: "SELECT id FROM orders", kind: dataStatement},
		"Insert":                {statement: "INSERT INTO orders VALUES (1)", kind: dataStatement},
		"ShowCreateTable":       {statement: "SHOW CREATE TABLE orders", kind: dataStatement},
		"Call":                  {statement: "CALL items_of(7)", kind: dataStatement},
		"Unparsed":              {statement: "XA START 'x'", kind: dataStatement},
		"Set":                   {statement: "SET time_zone = '+00:00'", kind: sessionSetting},
		"SetSessionScope":       {statement: "SET @@SESSION.sql_mode = CONCAT(@@sql_mode, ',STRICT_ALL_TABLES'), @@SESSION.wait_timeout = 1", kind: sessionSetting},
		"SetUserVariable":       {statement: "SET @mark = 1", kind: sessionSetting},
		"SetNames":              {statement: "SET NAMES utf8mb4 COLLATE utf8mb4_0900_ai_ci", kind: sessionSetting},
		"SetCharacterSet":       {statement: "SET CHARACTER SET utf8mb4", kind: sessionSetting},
		"SetAutocommit":         {statement: "SET autocommit=0", kind: sessionSetting},
		"SetTransaction":        {statement: "SET TRANSACTION ISOLATION LEVEL READ COMMITTED", kind: sessionSetting},
		"SetSessionTransaction": {statement: "SET SESSION TRANSACTION READ ONLY", kind: sessionSetting},
		"SetGlobal":             {statement: "SET GLOBAL max_connections = 10", kind: dataStatement},
		"SetGlobalAndSession":   {statement: "SET time_zone = '+00:00', @@GLOBAL.max_connections = 10", kind: dataStatement},
		"SetGlobalTransaction":  {statement: "SET GLOBAL TRANSACTION ISOLATION LEVEL SERIALIZABLE", kind: dataStatement},
		"SetPassword":           {statement: "SET PASSWORD = 'secret'", kind: dataStatement},
		"Use":                   {statement: "USE shop", kind: sessionSetting},
		"ReadSetting":           {statement: "SELECT @@session.transaction_isolation", kind: settingsRead},
		"ReadSettingsAsNames": {
			statement: "/* mysql-connector-j-9.7.0 */SELECT  @@session.auto_increment_increment AS auto_increment_increment, @@character_set_client AS character_set_client",
			kind:      settingsRead,
		},
		"ReadSettingAndConstant":  {statement: "SELECT @@FOREIGN_KEY_CHECKS, 1, 'a', NULL", kind: settingsRead},
		"ReadConstant":            {statement: "SELECT 1", kind: settingsRead},
		"ReadSettingFromDual":     {statement: "SELECT @@sql_mode FROM DUAL", kind: settingsRead},
		"ReadUserVariable":        {statement: "SELECT @mark", kind: dataStatement},
		"AssignUserVariable":      {statement: "SELECT @mark := 1", kind: dataStatement},
		"ReadFunction":            {statement: "SELECT LAST_INSERT_ID()", kind: dataStatement},
		"ReadSettingFromTable":    {statement: "SELECT @@sql_mode FROM orders", kind: dataStatement},
		"ReadSettingIntoVariable": {statement: "SELECT @@sql_mode INTO @mode", kind: dataStatement},
		"ReadSettingWhere":        {statement: "SELECT @@sql_mode WHERE 1 = 1", kind: dataStatement},
		"ReadSettingsInUnion":     {statement: "SELECT @@sql_mode UNION SELECT @@time_zone", kind: dataStatement},
		"ReadSubquery":            {statement: "SELECT (SELECT 1)", kind: dataStatement},
		"ShowVariables":           {statement: "SHOW VARIABLES LIKE 'sql_mode'", kind: unsupportedStatement, unsupported: "SHOW VARIABLES is not supported"},
		"Begin":                   {statement: "BEGIN", kind: transactionBegin},
		"StartTransaction":        {statement: "START TRANSACTION READ ONLY", kind: transactionBegin},
		"Commit":                  {statement: "COMMIT", kind: transactionEnd},
		"Rollback":                {statement: "ROLLBACK", kind: transactionEnd},
		"CommitAndChain":          {statement: "COMMIT AND CHAIN", kind: unsupportedStatement, unsupported: "COMMIT AND CHAIN and COMMIT RELEASE are not supported"},
		"RollbackRelease":         {statement: "ROLLBACK RELEASE", kind: unsupportedStatement, unsupported: "ROLLBACK AND CHAIN and ROLLBACK RELEASE are not supported"},
		"Savepoint":               {statement: "SAVEPOINT before", kind: savepointStatement},
		"RollbackToSavepoint":     {statement: "ROLLBACK TO SAVEPOINT before", kind: savepointStatement},
		"ReleaseSavepoint":        {statement: "RELEASE SAVEPOINT before", kind: savepointStatement},
		"Prepare":                 {statement: "PREPARE items FROM 'SELECT 1'", kind: unsupportedStatement, unsupported: "prepared statements are not supported"},
		"Execute":                 {statement: "EXECUTE items", kind: unsupportedStatement, unsupported: "prepared statements are not supported"},
		"Deallocate":              {statement: "DEALLOCATE PREPARE items", kind: unsupportedStatement, unsupported: "prepared statements are not supported"},
	} {
		t.Run(name, func(t *testing.T) {
			commands := normaliser.NewParser().Parse(test.statement)
			assert.Equal(t, 1, len(commands))
			kind, unsupported := classify(commands[0])
			assert.Equal(t, test.kind, kind)
			assert.Equal(t, test.unsupported, unsupported)
		})
	}
}

func TestDatabaseSelectionsChangeTheSession(t *testing.T) {
	kind, unsupported := classify(normaliser.UseDatabase{Name: "shop"})
	assert.Equal(t, sessionSetting, kind)
	assert.Equal(t, "", unsupported)
}

// Only data statements, and transaction statements inside a transaction, are paired. A transaction's ending is
// paired only when the transaction belongs to a request, because drivers end transactions themselves.
func TestStatementsArePairedByKindTransactionAndRequest(t *testing.T) {
	type place struct {
		kind    statementKind
		inside  bool
		request bool
	}
	expected := map[place]bool{
		{dataStatement, false, false}: true, {dataStatement, true, false}: true,
		{dataStatement, false, true}: true, {dataStatement, true, true}: true,
		{transactionEnd, true, true}: true,
		{savepointStatement, true, false}: true, {savepointStatement, true, true}: true,
	}
	requestID := typeid.Must(typeid.New[engine.RequestID]())
	for _, kind := range []statementKind{
		dataStatement, sessionSetting, settingsRead, transactionBegin, transactionEnd, savepointStatement, unsupportedStatement,
	} {
		for _, inside := range []bool{false, true} {
			for _, request := range []bool{false, true} {
				named := None[engine.RequestID]()
				if request {
					named = Some(requestID)
				}
				assert.Equal(t, expected[place{kind, inside, request}], paired(kind, inside, named),
					"kind %d inside %t request %t", kind, inside, request)
			}
		}
	}
}
