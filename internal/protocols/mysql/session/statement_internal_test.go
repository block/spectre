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
		"CallWithAVariable":     {statement: "CALL items_of(7, @count)", kind: Unsupported, unsupported: variablesAssigned},
		"SelectIntoVariable":    {statement: "SELECT id INTO @n FROM orders LIMIT 1", kind: Unsupported, unsupported: variablesAssigned},
		"SelectIntoAtTheEnd":    {statement: "SELECT id FROM orders LIMIT 1 INTO @n", kind: Unsupported, unsupported: variablesAssigned},
		"DoAssigning":           {statement: "DO @n := 7", kind: Unsupported, unsupported: variablesAssigned},
		"UpdateAssigning":       {statement: "UPDATE orders SET id = (@n := id + 1)", kind: Unsupported, unsupported: variablesAssigned},
		"SetAssigningAnother":   {statement: "SET @a = (@b := 1)", kind: Unsupported, unsupported: variablesAssigned},
		"SelectIntoOutfile":     {statement: "SELECT 1 INTO OUTFILE '/tmp/n'", kind: Data},
		"StringNamingAVariable": {statement: "SELECT 'INTO @n' FROM orders", kind: Data},
		"Set":                   {statement: "SET time_zone = '+00:00'", kind: Setting},
		"SetSessionScope":       {statement: "SET @@SESSION.sql_mode = CONCAT(@@sql_mode, ',STRICT_ALL_TABLES'), @@SESSION.wait_timeout = 1", kind: Setting},
		"SetUserVariable":       {statement: "SET @mark = 1", kind: Setting},
		"SetNames":              {statement: "SET NAMES utf8mb4 COLLATE utf8mb4_0900_ai_ci", kind: Setting},
		"SetCharacterSet":       {statement: "SET CHARACTER SET utf8mb4", kind: Setting},
		"SetAutocommit":         {statement: "SET autocommit=0", kind: Setting},
		"SetTransaction":        {statement: "SET TRANSACTION ISOLATION LEVEL READ COMMITTED", kind: Setting},
		"SetSessionTransaction": {statement: "SET SESSION TRANSACTION READ ONLY", kind: Setting},
		"SetGlobal":             {statement: "SET GLOBAL max_connections = 10", kind: Unsupported, unsupported: "SET GLOBAL is not supported"},
		"SetGlobalAndSession":   {statement: "SET time_zone = '+00:00', @@GLOBAL.max_connections = 10", kind: Unsupported, unsupported: "SET GLOBAL is not supported"},
		"SetGlobalTransaction":  {statement: "SET GLOBAL TRANSACTION ISOLATION LEVEL SERIALIZABLE", kind: Unsupported, unsupported: "SET GLOBAL is not supported"},
		"SetPersist":            {statement: "SET PERSIST max_connections = 10", kind: Unsupported, unsupported: "SET GLOBAL is not supported"},
		"SetPersistOnly":        {statement: "SET @@PERSIST_ONLY.max_connections = 10", kind: Unsupported, unsupported: "SET GLOBAL is not supported"},
		"SetPassword":           {statement: "SET PASSWORD = 'secret'", kind: Unsupported, unsupported: administrative},
		"CreateTable":           {statement: "CREATE TABLE scratch (id INT)", kind: Unsupported, unsupported: administrative},
		"CreateTemporaryTable":  {statement: "CREATE TEMPORARY TABLE scratch (id INT)", kind: Unsupported, unsupported: administrative},
		"AlterTable":            {statement: "ALTER TABLE orders ADD COLUMN note TEXT", kind: Unsupported, unsupported: administrative},
		"Truncate":              {statement: "TRUNCATE TABLE orders", kind: Unsupported, unsupported: administrative},
		"CreateDatabase":        {statement: "CREATE DATABASE shop", kind: Unsupported, unsupported: administrative},
		"Grant":                 {statement: "GRANT SELECT ON shop.* TO 'app'", kind: Unsupported, unsupported: administrative},
		"CreateUser":            {statement: "CREATE USER 'app' IDENTIFIED BY 'secret'", kind: Unsupported, unsupported: administrative},
		"Flush":                 {statement: "FLUSH TABLES", kind: Unsupported, unsupported: administrative},
		"KillOwnQuery":          {statement: "KILL QUERY 42", kind: Data},
		"LockTables":            {statement: "LOCK TABLES orders READ", kind: Data},
		"Use":                   {statement: "USE shop", kind: Setting},
		"ReadSetting":           {statement: "SELECT @@session.transaction_isolation", kind: SettingsRead},
		"ReadSettingsAsNames": {
			statement: "/* mysql-connector-j-9.7.0 */SELECT  @@session.auto_increment_increment AS auto_increment_increment, @@character_set_client AS character_set_client",
			kind:      SettingsRead,
		},
		"ReadSettingAndConstant": {statement: "SELECT @@FOREIGN_KEY_CHECKS, 1, 'a', NULL", kind: SettingsRead},
		"ReadConstant":           {statement: "SELECT 1", kind: SettingsRead},
		"ReadSettingFromDual":    {statement: "SELECT @@sql_mode FROM DUAL", kind: SettingsRead},
		"ReadSettingWithAHint": {
			statement:   "SELECT /*+ SET_VAR(time_zone='+01:00') */ @@session.time_zone",
			kind:        Unanswerable,
			unsupported: "settings reads with optimiser hints are not supported",
		},
		"ReadDecimal":              {statement: "SELECT @@sql_mode, 1.5", kind: Data},
		"ReadIntroducedString":     {statement: "SELECT _latin1'a'", kind: Data},
		"ReadHexString":            {statement: "SELECT X'41'", kind: Data},
		"ReadNonASCIIString":       {statement: "SELECT 'é'", kind: Data},
		"ReadUserVariable":         {statement: "SELECT @mark", kind: Data},
		"AssignUserVariable":       {statement: "SELECT @mark := 1", kind: Unsupported, unsupported: variablesAssigned},
		"ReadFunction":             {statement: "SELECT LAST_INSERT_ID()", kind: Data},
		"ReadSettingFromTable":     {statement: "SELECT @@sql_mode FROM orders", kind: Data},
		"ReadSettingIntoVariable":  {statement: "SELECT @@sql_mode INTO @mode", kind: Unsupported, unsupported: variablesAssigned},
		"ReadSettingWhere":         {statement: "SELECT @@sql_mode WHERE 1 = 1", kind: Data},
		"ReadSettingsInUnion":      {statement: "SELECT @@sql_mode UNION SELECT @@time_zone", kind: Data},
		"ReadSubquery":             {statement: "SELECT (SELECT 1)", kind: Data},
		"ShowVariables":            {statement: "SHOW VARIABLES LIKE 'sql_mode'", kind: Unanswerable, unsupported: "SHOW VARIABLES is not supported"},
		"Begin":                    {statement: "BEGIN", kind: Begin},
		"StartTransaction":         {statement: "START TRANSACTION READ ONLY", kind: Begin},
		"Commit":                   {statement: "COMMIT", kind: End},
		"Rollback":                 {statement: "ROLLBACK", kind: End},
		"BeginWork":                {statement: "BEGIN WORK", kind: Begin},
		"StartWithCharacteristics": {statement: "START TRANSACTION READ ONLY, WITH CONSISTENT SNAPSHOT", kind: Begin},
		"CommitWork":               {statement: "COMMIT WORK AND NO CHAIN NO RELEASE", kind: End},
		"CommitAndChain":           {statement: "COMMIT AND CHAIN", kind: Unsupported, unsupported: "AND CHAIN and RELEASE are not supported"},
		"RollbackRelease":          {statement: "ROLLBACK RELEASE", kind: Unsupported, unsupported: "AND CHAIN and RELEASE are not supported"},
		"RollbackWorkToSavepoint":  {statement: "ROLLBACK WORK TO before", kind: Savepoint},
		"Savepoint":                {statement: "SAVEPOINT before", kind: Savepoint},
		"RollbackToSavepoint":      {statement: "ROLLBACK TO SAVEPOINT before", kind: Savepoint},
		"ReleaseSavepoint":         {statement: "RELEASE SAVEPOINT before", kind: Savepoint},
		"Prepare":                  {statement: "PREPARE items FROM 'SELECT 1'", kind: Unsupported, unsupported: "prepared statements are not supported"},
		"Execute":                  {statement: "EXECUTE items", kind: Unsupported, unsupported: "prepared statements are not supported"},
		"Deallocate":               {statement: "DEALLOCATE PREPARE items", kind: Unsupported, unsupported: "prepared statements are not supported"},
	} {
		t.Run(name, func(t *testing.T) {
			commands := normaliser.NewParser().Parse(test.statement)
			assert.Equal(t, 1, len(commands))
			sorted := classify(commands[0])
			assert.Equal(t, test.kind, sorted.kind)
			assert.Equal(t, test.unsupported, sorted.unsupported)
		})
	}
}

// A statement that does not parse is unsupported, whatever it is, as the session cannot tell what it does.
func TestStatementsThatDoNotParseAreUnsupported(t *testing.T) {
	for _, sql := range []string{"XA START 'x'", "SET NAMES cp1251", "INSTALL COMPONENT 'file://c'", "START REPLICA"} {
		unparsed, ok := normaliser.NewParser().Parse(sql)[0].(normaliser.UnparsedQuery)
		assert.True(t, ok, sql)
		expected := classified{kind: Unsupported, unsupported: "the statement is not read: " + unparsed.Reason}
		assert.Equal(t, expected, classify(unparsed), sql)
	}
}

func TestDatabaseSelectionsChangeTheSession(t *testing.T) {
	assert.Equal(t, classified{kind: Setting}, classify(normaliser.UseDatabase{Name: "shop"}))
}

// Data statements are always paired, and so are transaction ends and savepoint statements in a transaction.
// An end is paired only when its transaction belongs to a request, because drivers end transactions themselves.
func TestStatementsArePairedByWhatTheyDo(t *testing.T) {
	requestID := Some(typeid.Must(typeid.New[engine.RequestID]()))
	for name, test := range map[string]struct {
		statement Statement
		requestID Option[engine.RequestID]
		paired    bool
	}{
		"Data":                      {statement: Statement{Kind: Data}, paired: true},
		"Setting":                   {statement: Statement{Kind: Setting}, requestID: requestID},
		"SettingsRead":              {statement: Statement{Kind: SettingsRead}, requestID: requestID},
		"Begin":                     {statement: Statement{Kind: Begin}, requestID: requestID},
		"BeginEndingATransaction":   {statement: Statement{Kind: Begin, Ends: Some(Commit)}, requestID: requestID, paired: true},
		"EndOfARequest":             {statement: Statement{Kind: End, Ends: Some(Rollback)}, requestID: requestID, paired: true},
		"EndOfNoRequest":            {statement: Statement{Kind: End, Ends: Some(Commit)}},
		"EndOutsideATransaction":    {statement: Statement{Kind: End}, requestID: requestID},
		"AutocommitEndingOne":       {statement: Statement{Kind: Setting, Ends: Some(Commit)}, requestID: requestID, paired: true},
		"Savepoint":                 {statement: Statement{Kind: Savepoint, Savepoint: Some(SavepointChange{Action: SetSavepoint, Depth: 1})}, paired: true},
		"SavepointOutside":          {statement: Statement{Kind: Savepoint}, requestID: requestID},
		"SavepointTheServerRefuses": {statement: Statement{Kind: Savepoint, Fails: Some(normaliser.Error{Code: 1305})}, requestID: requestID},
		"Unsupported":               {statement: Statement{Kind: Unsupported}, requestID: requestID},
		"Unanswerable":              {statement: Statement{Kind: Unanswerable}, requestID: requestID},
	} {
		t.Run(name, func(t *testing.T) {
			assert.Equal(t, test.paired, test.statement.Paired(test.requestID))
		})
	}
}
