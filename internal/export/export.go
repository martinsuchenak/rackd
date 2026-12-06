package export

import (
	"encoding/csv"
	"encoding/json"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/martinsuchenak/rackd/pkg/model"
)

// Format represents the export format
type Format string

const (
	FormatJSON Format = "json"
	FormatCSV  Format = "csv"
)

// SafeCell neutralizes CSV formula injection: spreadsheet applications
// (Excel, LibreOffice, Google Sheets) interpret a cell as a formula when it
// starts with =, +, -, @, or with a tab or line break before one.
// Prefixing a single quote forces the value to be treated as text. Write the
// result with encoding/csv, which quotes a cell holding a comma, quote, CR or
// LF, so a line break inside a value can't start a new row whose first cell
// escaped this check.
func SafeCell(value string) string {
	if value == "" {
		return value
	}
	switch value[0] {
	case '=', '+', '-', '@', '\t', '\r', '\n':
		return "'" + value
	}
	if strings.HasPrefix(value, "\u2028") || strings.HasPrefix(value, "\u2029") {
		return "'" + value
	}
	return value
}

// WriteCSV writes header and rows as CSV, every cell passed through SafeCell.
func WriteCSV(w io.Writer, header []string, rows [][]string) error {
	cw := csv.NewWriter(w)
	if err := cw.Write(header); err != nil {
		return err
	}
	for _, row := range rows {
		safe := make([]string, len(row))
		for i, cell := range row {
			safe[i] = SafeCell(cell)
		}
		if err := cw.Write(safe); err != nil {
			return err
		}
	}
	cw.Flush()
	return cw.Error()
}

// ExportDevices exports devices to the specified format
func ExportDevices(devices []model.Device, format Format, w io.Writer) error {
	switch format {
	case FormatJSON:
		return exportDevicesJSON(devices, w)
	case FormatCSV:
		return exportDevicesCSV(devices, w)
	default:
		return fmt.Errorf("unsupported format: %s", format)
	}
}

func exportDevicesJSON(devices []model.Device, w io.Writer) error {
	encoder := json.NewEncoder(w)
	encoder.SetIndent("", "  ")
	return encoder.Encode(devices)
}

func exportDevicesCSV(devices []model.Device, w io.Writer) error {
	writer := csv.NewWriter(w)
	defer writer.Flush()

	// Write header
	header := []string{"id", "name", "hostname", "description", "make_model", "os", "datacenter_id", "username", "location", "addresses", "tags", "domains", "created_at", "updated_at"}
	if err := writer.Write(header); err != nil {
		return err
	}

	// Write rows
	for _, device := range devices {
		row := []string{
			SafeCell(device.ID),
			SafeCell(device.Name),
			SafeCell(device.Hostname),
			SafeCell(device.Description),
			SafeCell(device.MakeModel),
			SafeCell(device.OS),
			SafeCell(device.DatacenterID),
			SafeCell(device.Username),
			SafeCell(device.Location),
			SafeCell(joinAddresses(device.Addresses)),
			SafeCell(strings.Join(device.Tags, ";")),
			SafeCell(strings.Join(device.Domains, ";")),
			device.CreatedAt.Format(time.RFC3339),
			device.UpdatedAt.Format(time.RFC3339),
		}
		if err := writer.Write(row); err != nil {
			return err
		}
	}

	return nil
}

func joinAddresses(addresses []model.Address) string {
	var parts []string
	for _, addr := range addresses {
		parts = append(parts, fmt.Sprintf("%s:%s", addr.NetworkID, addr.IP))
	}
	return strings.Join(parts, ";")
}

// ExportNetworks exports networks to the specified format
func ExportNetworks(networks []model.Network, format Format, w io.Writer) error {
	switch format {
	case FormatJSON:
		return exportNetworksJSON(networks, w)
	case FormatCSV:
		return exportNetworksCSV(networks, w)
	default:
		return fmt.Errorf("unsupported format: %s", format)
	}
}

func exportNetworksJSON(networks []model.Network, w io.Writer) error {
	encoder := json.NewEncoder(w)
	encoder.SetIndent("", "  ")
	return encoder.Encode(networks)
}

func exportNetworksCSV(networks []model.Network, w io.Writer) error {
	writer := csv.NewWriter(w)
	defer writer.Flush()

	// Write header
	header := []string{"id", "name", "subnet", "vlan_id", "description", "datacenter_id", "created_at", "updated_at"}
	if err := writer.Write(header); err != nil {
		return err
	}

	// Write rows
	for _, network := range networks {
		row := []string{
			SafeCell(network.ID),
			SafeCell(network.Name),
			SafeCell(network.Subnet),
			fmt.Sprintf("%d", network.VLANID),
			SafeCell(network.Description),
			SafeCell(network.DatacenterID),
			network.CreatedAt.Format(time.RFC3339),
			network.UpdatedAt.Format(time.RFC3339),
		}
		if err := writer.Write(row); err != nil {
			return err
		}
	}

	return nil
}

// ExportDatacenters exports datacenters to the specified format
func ExportDatacenters(datacenters []model.Datacenter, format Format, w io.Writer) error {
	switch format {
	case FormatJSON:
		return exportDatacentersJSON(datacenters, w)
	case FormatCSV:
		return exportDatacentersCSV(datacenters, w)
	default:
		return fmt.Errorf("unsupported format: %s", format)
	}
}

func exportDatacentersJSON(datacenters []model.Datacenter, w io.Writer) error {
	encoder := json.NewEncoder(w)
	encoder.SetIndent("", "  ")
	return encoder.Encode(datacenters)
}

func exportDatacentersCSV(datacenters []model.Datacenter, w io.Writer) error {
	writer := csv.NewWriter(w)
	defer writer.Flush()

	// Write header
	header := []string{"id", "name", "location", "description", "created_at", "updated_at"}
	if err := writer.Write(header); err != nil {
		return err
	}

	// Write rows
	for _, dc := range datacenters {
		row := []string{
			SafeCell(dc.ID),
			SafeCell(dc.Name),
			SafeCell(dc.Location),
			SafeCell(dc.Description),
			dc.CreatedAt.Format(time.RFC3339),
			dc.UpdatedAt.Format(time.RFC3339),
		}
		if err := writer.Write(row); err != nil {
			return err
		}
	}

	return nil
}
