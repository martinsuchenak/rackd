package audit

import (
	"bytes"
	"encoding/json"
	"time"

	"github.com/martinsuchenak/rackd/internal/export"
	"github.com/martinsuchenak/rackd/pkg/model"
)

// Export audit logs to JSON
func ExportAuditLogsJSON(logs []model.AuditLog) ([]byte, error) {
	return json.MarshalIndent(logs, "", "  ")
}

// ExportAuditLogsCSV exports audit logs as CSV. Usernames, errors and
// resource IDs can hold text a user chose, so every cell goes through the
// shared formula guard and a real CSV writer.
func ExportAuditLogsCSV(logs []model.AuditLog) ([]byte, error) {
	rows := make([][]string, 0, len(logs))
	for _, log := range logs {
		rows = append(rows, []string{
			log.ID, log.Timestamp.Format(time.RFC3339), log.Action, log.Resource, log.ResourceID,
			log.UserID, log.Username, log.IPAddress, log.Status, log.Error, log.Source,
		})
	}
	var buf bytes.Buffer
	header := []string{"ID", "Timestamp", "Action", "Resource", "ResourceID", "UserID", "Username", "IPAddress", "Status", "Error", "Source"}
	if err := export.WriteCSV(&buf, header, rows); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}
