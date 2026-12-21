package mysql

import (
	"sync"

	"github.com/alecthomas/errors"
	. "github.com/alecthomas/types/optional"
	"github.com/go-mysql-org/go-mysql/mysql"

	"github.com/block/spectre/internal/protocols/mysql/normaliser"
	"github.com/block/spectre/internal/proxy"
)

// Estimated memory of a saved reply, column, row and value, besides their text.
const (
	replyBytes  = 64
	columnBytes = 128
	rowBytes    = 48
	valueBytes  = 32
)

// savedReply is a reference reply kept for a candidate claim. It holds memory from
// the budget until released.
type savedReply struct {
	reply normaliser.Reply
	// transaction is the reference transaction the reply names, if it is the first unit of one.
	transaction Option[transactionID]
	// statement is the reference's statement, which compare rules check the candidate's against.
	statement Option[normaliser.Statement]
	budget    *proxy.Budget
	size      int
	release   sync.Once
}

// reserveReply claims a reply's memory from budget, and reports whether it fits.
func reserveReply(budget *proxy.Budget, reply normaliser.Reply, statement Option[normaliser.Statement]) (*savedReply, bool) {
	size := replySize(reply) + statementSize(statement)
	if !budget.Reserve(size) {
		return nil, false
	}
	return &savedReply{reply: reply, statement: statement, budget: budget, size: size}, true
}

// statementSize estimates the memory a saved statement holds.
func statementSize(statement Option[normaliser.Statement]) int {
	saved, ok := statement.Get()
	if !ok {
		return 0
	}
	size := replyBytes + len(saved.Database) + 2*len(saved.Query.SQL)
	for _, value := range saved.Values {
		size += valueBytes + len(value.Default(""))
	}
	return size
}

// name records the reference transaction that the reply is the first unit of, if any.
func (s *savedReply) name(transaction Option[transactionID]) {
	s.transaction = transaction
}

// names is the reference transaction that the reply is the first unit of, if any.
func (s *savedReply) names() Option[transactionID] {
	return s.transaction
}

// claimed is the saved reply, with the reference's statement if it is kept.
func (s *savedReply) claimed() normaliser.Claimed {
	return normaliser.Claimed{Reply: s.reply, Statement: s.statement}
}

// Release returns the reply's memory to the budget.
func (s *savedReply) Release() {
	s.release.Do(func() { s.budget.Release(s.size) })
}

// replySize estimates the memory a saved reply holds.
func replySize(reply normaliser.Reply) int {
	size := replyBytes
	switch reply := reply.(type) {
	case normaliser.Rows:
		for _, column := range reply.Columns {
			size += columnBytes + len(column.Schema) + len(column.Table) + len(column.OrgTable) +
				len(column.Name) + len(column.OrgName)
		}
		for _, row := range reply.Rows {
			size += rowBytes
			for _, value := range row {
				size += valueBytes + len(value.Default(""))
			}
		}
	case normaliser.OK:
	case normaliser.Error:
		size += len(reply.State) + len(reply.Message)
	}
	return size
}

// resultOf converts a reply for the wire library, which sends an error as the database would.
func resultOf(reply normaliser.Reply) (*mysql.Result, error) {
	switch reply := reply.(type) {
	case normaliser.Rows:
		return mysql.NewResult(resultsetOf(reply)), nil
	case normaliser.OK:
		return &mysql.Result{AffectedRows: reply.AffectedRows, InsertId: reply.InsertID, Status: reply.Status, Warnings: reply.Warnings}, nil
	case normaliser.Error:
		return nil, &mysql.MyError{Code: reply.Code, Message: reply.Message, State: reply.State}
	}
	return nil, errors.Errorf("unknown reply %T", reply)
}

// resultsetOf encodes rows in the text protocol.
func resultsetOf(rows normaliser.Rows) *mysql.Resultset {
	result := mysql.NewResultset(len(rows.Columns))
	for index, column := range rows.Columns {
		result.Fields[index] = &mysql.Field{
			Schema: []byte(column.Schema), Table: []byte(column.Table), OrgTable: []byte(column.OrgTable),
			Name: []byte(column.Name), OrgName: []byte(column.OrgName), Charset: column.Charset,
			ColumnLength: column.Length, Type: column.Type, Flag: column.Flags, Decimal: column.Decimals,
		}
		result.FieldNames[column.Name] = index
	}
	for _, row := range rows.Rows {
		data := mysql.RowData{}
		for _, value := range row {
			text, ok := value.Get()
			if !ok {
				data = append(data, 0xfb)
				continue
			}
			data = append(data, mysql.PutLengthEncodedString([]byte(text))...)
		}
		result.RowDatas = append(result.RowDatas, data)
	}
	return result
}
