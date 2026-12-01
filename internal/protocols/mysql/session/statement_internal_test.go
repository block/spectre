package session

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
		kind        Kind
		unsupported string
	}{
		"Select":                {statement: "SELECT id FROM orders", kind: Data},
		"Insert":                {statement: "INSERT INTO orders VALUES (1)", kind: Data},
		"ShowCreateTable":       {statement: "SHOW CREATE TABLE orders", kind: Data},
		"Call":                  {statement: "CALL items_of(7)", kind: Data},
		"Unparsed":              {statement: "XA START 'x'", kind: Data},
		"Set":                   {statement: "SET time_zone = '+00:00'", kind: Setting},
		"SetSessionScope":       {statement: "SET @@SESSION.sql_mode = CONCAT(@@sql_mode, ',STRICT_ALL_TABLES'), @@SESSION.wait_timeout = 1", kind: Setting},
		"SetUserVariable":       {statement: "SET @mark = 1", kind: Setting},
		"SetNames":              {statement: "SET NAMES utf8mb4 COLLATE utf8mb4_0900_ai_ci", kind: Setting},
		"SetCharacterSet":       {statement: "SET CHARACTER SET utf8mb4", kind: Setting},
		"SetAutocommit":         {statement: "SET autocommit=0", kind: Setting},
		"SetTransaction":        {statement: "SET TRANSACTION ISOLATION LEVEL READ COMMITTED", kind: Setting},
		"SetSessionTransaction": {statement: "SET SESSION TRANSACTION READ ONLY", kind: Setting},
		"SetGlobal":             {statement: "SET GLOBAL max_connections = 10", kind: Data},
		"SetGlobalAndSession":   {statement: "SET time_zone = '+00:00', @@GLOBAL.max_connections = 10", kind: Data},
		"SetGlobalTransaction":  {statement: "SET GLOBAL TRANSACTION ISOLATION LEVEL SERIALIZABLE", kind: Data},
		"SetPassword":           {statement: "SET PASSWORD = 'secret'", kind: Data},
		"Use":                   {statement: "USE shop", kind: Setting},
		"ReadSetting":           {statement: "SELECT @@session.transaction_isolation", kind: SettingsRead},
		"ReadSettingsAsNames": {
			statement: "/* mysql-connector-j-9.7.0 */SELECT  @@session.auto_increment_increment AS auto_increment_increment, @@character_set_client AS character_set_client",
			kind:      SettingsRead,
		},
		"ReadSettingAndConstant":  {statement: "SELECT @@FOREIGN_KEY_CHECKS, 1, 'a', NULL", kind: SettingsRead},
		"ReadConstant":            {statement: "SELECT 1", kind: SettingsRead},
		"ReadSettingFromDual":     {statement: "SELECT @@sql_mode FROM DUAL", kind: SettingsRead},
		"ReadUserVariable":        {statement: "SELECT @mark", kind: Data},
		"AssignUserVariable":      {statement: "SELECT @mark := 1", kind: Data},
		"ReadFunction":            {statement: "SELECT LAST_INSERT_ID()", kind: Data},
		"ReadSettingFromTable":    {statement: "SELECT @@sql_mode FROM orders", kind: Data},
		"ReadSettingIntoVariable": {statement: "SELECT @@sql_mode INTO @mode", kind: Data},
		"ReadSettingWhere":        {statement: "SELECT @@sql_mode WHERE 1 = 1", kind: Data},
		"ReadSettingsInUnion":     {statement: "SELECT @@sql_mode UNION SELECT @@time_zone", kind: Data},
		"ReadSubquery":            {statement: "SELECT (SELECT 1)", kind: Data},
		"ShowVariables":           {statement: "SHOW VARIABLES LIKE 'sql_mode'", kind: Unsupported, unsupported: "SHOW VARIABLES is not supported"},
		"Begin":                   {statement: "BEGIN", kind: Begin},
		"StartTransaction":        {statement: "START TRANSACTION READ ONLY", kind: Begin},
		"Commit":                  {statement: "COMMIT", kind: End},
		"Rollback":                {statement: "ROLLBACK", kind: End},
		"CommitAndChain":          {statement: "COMMIT AND CHAIN", kind: Unsupported, unsupported: "COMMIT AND CHAIN and COMMIT RELEASE are not supported"},
		"RollbackRelease":         {statement: "ROLLBACK RELEASE", kind: Unsupported, unsupported: "ROLLBACK AND CHAIN and ROLLBACK RELEASE are not supported"},
		"Savepoint":               {statement: "SAVEPOINT before", kind: Savepoint},
		"RollbackToSavepoint":     {statement: "ROLLBACK TO SAVEPOINT before", kind: Savepoint},
		"ReleaseSavepoint":        {statement: "RELEASE SAVEPOINT before", kind: Savepoint},
		"Prepare":                 {statement: "PREPARE items FROM 'SELECT 1'", kind: Unsupported, unsupported: "prepared statements are not supported"},
		"Execute":                 {statement: "EXECUTE items", kind: Unsupported, unsupported: "prepared statements are not supported"},
		"Deallocate":              {statement: "DEALLOCATE PREPARE items", kind: Unsupported, unsupported: "prepared statements are not supported"},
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
	assert.Equal(t, Setting, kind)
	assert.Equal(t, "", unsupported)
}

// Only data statements, and transaction statements inside a transaction, are paired. A transaction's ending is
// paired only when the transaction belongs to a request, because drivers end transactions themselves.
func TestStatementsArePairedByKindTransactionAndRequest(t *testing.T) {
	type place struct {
		kind    Kind
		inside  bool
		request bool
	}
	expected := map[place]bool{
		{Data, false, false}: true, {Data, true, false}: true,
		{Data, false, true}: true, {Data, true, true}: true,
		{End, true, true}:        true,
		{Savepoint, true, false}: true, {Savepoint, true, true}: true,
	}
	requestID := typeid.Must(typeid.New[engine.RequestID]())
	for _, kind := range []Kind{
		Data, Setting, SettingsRead, Begin, End, Savepoint, Unsupported,
	} {
		for _, inside := range []bool{false, true} {
			for _, request := range []bool{false, true} {
				named := None[engine.RequestID]()
				if request {
					named = Some(requestID)
				}
				assert.Equal(t, expected[place{kind, inside, request}], kind.Paired(inside, named),
					"kind %d inside %t request %t", kind, inside, request)
			}
		}
	}
}
