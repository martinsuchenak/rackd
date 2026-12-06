package audit

import (
	"bytes"
	"encoding/csv"
	"testing"
	"time"

	"github.com/martinsuchenak/rackd/pkg/model"
)

// A value holding a CR or LF stays in its cell, and no cell a spreadsheet
// reads starts a formula (Strix vuln-0001).
func TestExportAuditLogsCSVKeepsRowsAndNeutralizesFormulas(t *testing.T) {
	logs := []model.AuditLog{
		{ID: "1", Timestamp: time.Now(), Username: "lowpriv1\r=cmd|' /C calc'!A0", Action: "update"},
		{ID: "2", Timestamp: time.Now(), Username: "=HYPERLINK(\"http://x\")", Error: "a,\"b\"\nc"},
		{ID: "3", Timestamp: time.Now(), Username: "\n@SUM(1)", ResourceID: "\u2028+1"},
	}
	data, err := ExportAuditLogsCSV(logs)
	if err != nil {
		t.Fatal(err)
	}
	// Spreadsheets end a row at a lone CR, which Go's reader doesn't, so check
	// the raw output too: the cell holding one must be quoted.
	if !bytes.Contains(data, []byte(`,"lowpriv1`+"\r")) {
		t.Errorf("username with a CR not quoted:\n%q", data)
	}
	rows, err := csv.NewReader(bytes.NewReader(data)).ReadAll()
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != len(logs)+1 {
		t.Fatalf("got %d rows, want %d:\n%s", len(rows), len(logs)+1, data)
	}
	if rows[1][6] != "lowpriv1\n=cmd|' /C calc'!A0" && rows[1][6] != "lowpriv1\r=cmd|' /C calc'!A0" {
		t.Errorf("username cell = %q; want the value kept in one cell", rows[1][6])
	}
	if rows[2][9] != "a,\"b\"\nc" {
		t.Errorf("error cell = %q", rows[2][9])
	}
	for i, row := range rows[1:] {
		for j, cell := range row {
			if cell != "" && (cell[0] == '=' || cell[0] == '+' || cell[0] == '@' || cell[0] == '\n' || cell[0] == '\r') {
				t.Errorf("row %d cell %d = %q starts a formula", i+1, j, cell)
			}
		}
	}
}
