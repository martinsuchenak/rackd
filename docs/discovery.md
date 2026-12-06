# Discovery

Rackd's discovery system scans networks for hosts and lets you promote what it finds into the device inventory. Scans probe TCP ports and, for full and deep scans, also listen for NetBIOS, mDNS and LLDP announcements. A scan run with a [scan profile](#scan-profiles) can also log in over SSH and query SNMP with stored credentials.

## Overview

The discovery system consists of:
- **Network Scanning**: Discovery of hosts on a network
- **Scan Types**: Quick, full and deep scans, plus custom port lists in scan profiles
- **Credentials**: Encrypted storage of SSH and SNMP credentials
- **Scheduled Scans**: Recurring scans driven by cron expressions
- **Device Promotion**: Converting discovered hosts to managed inventory

## Scan Types

#### Quick Scan
- **Ports**: 22, 80, 443, 3389
- **Use Case**: Initial network discovery, connectivity checks

#### Full Scan
- **Ports**: 21, 22, 23, 25, 53, 80, 110, 143, 443, 445, 993, 995, 3306, 3389, 5432, 8080
- **Also**: NetBIOS, mDNS and LLDP listeners
- **Use Case**: Detailed service discovery

#### Deep Scan
- **Ports**: The top 100 most common ports
- **Also**: NetBIOS, mDNS and LLDP listeners, and OS fingerprinting
- **Use Case**: Complete network mapping

Every scan grabs service banners from the open ports it finds. Without a profile, Rackd picks the number of workers and the probe timeouts itself, based on the subnet size and scan type.

## Scan Profiles

A scan profile describes a whole scan: its type and ports, how many hosts to probe at once, how long to spend on each host, and which SNMP and SSH credentials to use. [Scheduled scans](#scheduled-scans) always use a profile; manual scans use one when you pass `--profile` (`profile_id` in the API).

```go
type ScanProfile struct {
    ID          string    `json:"id"`
    Name        string    `json:"name"`
    ScanType    string    `json:"scan_type"`
    Ports       []int     `json:"ports,omitempty"`
    EnableSNMP  bool      `json:"enable_snmp"`
    EnableSSH   bool      `json:"enable_ssh"`
    SNMPCredentialID string `json:"snmp_credential_id,omitempty"`
    SSHCredentialID  string `json:"ssh_credential_id,omitempty"`
    TimeoutSec  int       `json:"timeout_sec"`
    MaxWorkers  int       `json:"max_workers"`
    Description string    `json:"description,omitempty"`
}
```

### Creating Scan Profiles

```bash
rackd scan-profile create \
  --name "Production Network Scan" \
  --type custom \
  --ports 22,80,443,8080,9090 \
  --description "Custom profile for production networks"
```

### Profile Parameters

- **scan_type**: `quick`, `full`, `deep`, or `custom`
- **ports**: Port list; when set, it replaces the scan type's ports
- **timeout_sec**: The time budget for one host, in seconds (CLI default 30). The port probe always completes; once the budget is spent, the probes still to come for that host (reverse DNS, SSH, SNMP) are skipped and the host is kept with what was found.
- **max_workers**: How many hosts are probed at once, 1-100 (CLI default 10)
- **enable_snmp** with **snmp_credential_id**: Query each host over SNMP with this credential (`snmp_v2c` or `snmp_v3`). The SNMP system name feeds the hostname, and interface MACs fill in a missing MAC address.
- **enable_ssh** with **ssh_credential_id**: Log in to each host over SSH (port 22) with this credential (`ssh_key` or `ssh_password`) to read its hostname and OS.

A probe that is enabled without a credential is skipped. Saving a profile checks that its credentials exist and are the right type; deleting a credential removes it from every profile that names it.

Using a credential needs the `credentials:update` permission, which the built-in admin and operator roles have: attaching one to a profile or switching its probe on, starting a scan with a profile that uses one, and scheduling such a profile. A scan offers the credential to every host it probes, so this keeps users who can run scans but not manage credentials from aiming one at a host they control. Editing other fields of a credentialed profile needs no extra permission.

```bash
rackd scan-profile create --name "Core switches" --type full \
  --snmp --snmp-credential <snmp-credential-id> \
  --ssh --ssh-credential <ssh-credential-id> \
  --timeout 45 --workers 20
```

### Built-in Profiles

Rackd seeds three profiles:

- **Quick Scan** (`default-quick`)
- **Full Scan** (`default-full`)
- **Deep Scan** (`default-deep`)

## Credentials

Rackd stores SSH and SNMP credentials encrypted with `ENCRYPTION_KEY`. A scan uses them only through a [scan profile](#scan-profiles) that enables SNMP or SSH and names a credential.

A credentialed scan offers the credential to every host it probes in the network, so scan only networks you trust with it. SSH uses trust on first use: the first host key seen for an address is stored, and a later scan refuses a host whose key changed. Prefer `ssh_key` credentials over `ssh_password`, since a password is sent to the host, and SNMPv3 over v2c.

Credential types are `ssh_password`, `ssh_key`, `snmp_v2c` and `snmp_v3`. Create them on the web UI's Credentials page or through the API:

```bash
curl -H "Authorization: Bearer $RACKD_TOKEN" -X POST http://localhost:8080/api/v1/credentials \
  -H "Content-Type: application/json" \
  -d '{
    "name": "SNMP Secure",
    "type": "snmp_v3",
    "snmp_v3_user": "<user>",
    "snmp_v3_auth": "<auth-password>",
    "snmp_v3_priv": "<priv-password>"
  }'
```

Other fields: `snmp_community` (for `snmp_v2c`), `ssh_username`, `ssh_key_id`, `datacenter_id` and `description`. Secrets are never returned.

`DISCOVERY_SNMPV2C_ENABLED` (default `false`) allows SNMPv2c, which sends the community string in cleartext. While it is off, a profile with an `snmp_v2c` credential skips SNMP.

## Network Scanning

### Manual Scans

```bash
# Quick scan of a network
rackd discovery scan --network <network-id> --type quick

# Full port scan
rackd discovery scan --network <network-id> --type full

# Scan with a profile (its type, ports, timeouts and credentials)
rackd discovery scan --network <network-id> --profile <profile-id>
```

### Scan Status and Monitoring

The CLI starts scans and lists discovered hosts. Follow and cancel scans with the API or the web UI's Discovery page:

```bash
# List scans (optionally ?network_id=<network-id>)
curl -H "Authorization: Bearer $RACKD_TOKEN" http://localhost:8080/api/v1/discovery/scans

# Check one scan
curl -H "Authorization: Bearer $RACKD_TOKEN" http://localhost:8080/api/v1/discovery/scans/<scan-id>

# Cancel a running scan
curl -H "Authorization: Bearer $RACKD_TOKEN" -X POST http://localhost:8080/api/v1/discovery/scans/<scan-id>/cancel
```

### Scan Limitations

- **Maximum subnet size**: /16 (65,536 hosts)
- **Addresses never scanned**: subnets that include loopback (`127.0.0.0/8`, `::1`), link-local (`169.254.0.0/16`, which includes cloud metadata services, and `fe80::/10`), unspecified (`0.0.0.0/8`, `::`), multicast, reserved (`240.0.0.0/4`), IPv4-mapped IPv6 addresses or the IPv6 transition prefixes that carry an IPv4 address (NAT64 `64:ff9b::/96` and `64:ff9b:1::/48`, 6to4 `2002::/16`, Teredo `2001::/32`) are refused with `400`; scan an IPv4 network by its IPv4 subnet. Private ranges can be scanned.
- **Scans at once**: at most 4 scans run at the same time across the server; another is refused with `429 TOO_MANY_SCANS` until one finishes
- **Workers and timeouts**: chosen automatically per scan (1-100 workers, 0.5-10 seconds per probe), unless a profile sets them

## Scheduled Scans

Recurring scans that run a scan profile on a network, using cron expressions.

### Creating Scheduled Scans

```bash
rackd scheduled-scan create \
  --name "Nightly Network Scan" \
  --network <network-id> \
  --profile <profile-id> \
  --cron "0 2 * * *" \
  --description "Daily scan at 2 AM"
```

### Cron Expression Examples

- `0 2 * * *` - Daily at 2:00 AM
- `0 */6 * * *` - Every 6 hours
- `0 9 * * 1` - Every Monday at 9:00 AM
- `*/30 * * * *` - Every 30 minutes

### Managing Scheduled Scans

```bash
# List scheduled scans
rackd scheduled-scan list

# Enable/disable schedule
rackd scheduled-scan update --id <schedule-id> --enable
rackd scheduled-scan update --id <schedule-id> --disable

# Update schedule
rackd scheduled-scan update --id <schedule-id> --cron "0 3 * * *"

# Delete schedule
rackd scheduled-scan delete --id <schedule-id>
```

### Minimum Interval

Scheduled scans have a minimum interval of 5 minutes to prevent system overload.

## Discovered Devices

Scan results are stored as discovered devices.

### Device Information

```go
type DiscoveredDevice struct {
    ID                 string        `json:"id"`
    IP                 string        `json:"ip"`
    MACAddress         string        `json:"mac_address"`
    Hostname           string        `json:"hostname"`
    NetworkID          string        `json:"network_id"`
    Status             string        `json:"status"`
    Confidence         int           `json:"confidence"`
    OSGuess            string        `json:"os_guess"`
    Vendor             string        `json:"vendor"`
    OpenPorts          []int         `json:"open_ports"`
    Services           []ServiceInfo `json:"services"`
    FirstSeen          time.Time     `json:"first_seen"`
    LastSeen           time.Time     `json:"last_seen"`
    PromotedToDeviceID string        `json:"promoted_to_device_id,omitempty"`
    MatchedDeviceID    string        `json:"matched_device_id,omitempty"`
    MatchedDeviceName  string        `json:"matched_device_name,omitempty"`
}
```

### Viewing Discovered Devices

```bash
# List discovered devices on a network
rackd discovery list --network <network-id>

# JSON output
rackd discovery list --output json
```

## Device Promotion

Convert discovered devices to managed inventory items.

### Hosts already in the inventory

A discovered host is in the inventory when a device is already it: the device
it was promoted to, or a device with an address on the host's IP, on the
host's network or with no network set. This is worked out when the list is
read, so a device added after a scan matches straight away.

- The web UI shows "In inventory: <device>" instead of Promote, linking to the
  device, and **New only** hides those hosts.
- `rackd discovery list` shows the device in its IN INVENTORY column, and the
  API returns it as `matched_device_id` and `matched_device_name`.
- Promoting such a host answers `409 ALREADY_EXISTS`, naming the device,
  instead of creating a second device with the same address.
- The dashboard counts only hosts that aren't in the inventory, and a device a
  scan keeps finding isn't counted as stale.

### Promotion Process

```bash
# Promote discovered device to inventory
rackd discovery promote --discovered-id <discovered-device-id> --name "Web Server 01"
```

The device gets the host's IP, hostname, OS and vendor; open ports, services
and the MAC address go in its description.

### Promotion Benefits

- **Inventory Management**: Track devices in centralized inventory
- **Relationship Mapping**: Define device dependencies
- **Monitoring Integration**: Enable monitoring and alerting
- **Asset Tracking**: Maintain device lifecycle information

## Configuration

### Environment Variables

```bash
# Discovery settings
DISCOVERY_INTERVAL=24h          # How often scheduled discovery rules run
DISCOVERY_CLEANUP_DAYS=30       # Delete discovered devices not seen for this long
DISCOVERY_SCAN_ON_STARTUP=false # Run discovery rules when the server starts

# Credential encryption (64 hex characters: openssl rand -hex 32)
ENCRYPTION_KEY=<key>
```

At most 4 scans run at once. Workers and per-host timeouts are chosen automatically for each scan.

### Performance Tuning

- **Scan Type**: Quick scans probe 4 ports, deep scans 100
- **Scan Intervals**: Consider network size and change frequency
- **Cleanup Settings**: Manage storage of scan history

## API Integration

### REST API Endpoints

```bash
# Start scan (scan_type: quick, full or deep; default quick)
POST /api/v1/discovery/networks/{network-id}/scan
{
  "scan_type": "full"
}

# Get scan status
GET /api/v1/discovery/scans/{scan-id}

# List discovered devices
GET /api/v1/discovery/devices?network_id=net-123

# Promote device
POST /api/v1/discovery/devices/{device-id}/promote
{
  "name": "Server 01",
  "make_model": "Dell PowerEdge R640",
  "datacenter_id": "dc-789"
}
```

## Troubleshooting

### Common Issues

#### Scan Failures
- **Network unreachable**: Check network configuration and routing
- **Too many scans**: Wait for a running scan to finish (`429 TOO_MANY_SCANS`)
- **Subnet refused**: Subnets larger than /16 or covering the ranges listed under [Scan Limitations](#scan-limitations) can't be scanned

### Debug Mode

Enable debug logging for detailed scan information:

```bash
LOG_LEVEL=debug rackd server
```

### Performance Monitoring

Monitor scan performance and resource usage:

```bash
# Check active scans (look for "status": "running")
curl -H "Authorization: Bearer $RACKD_TOKEN" http://localhost:8080/api/v1/discovery/scans

# Monitor system resources
top -p $(pgrep rackd)

# Check network utilization
iftop -i eth0
```

## Security Considerations

### Network Security
- **Scan Detection**: Network scans may trigger security alerts
- **Rate Limiting**: Use appropriate scan intervals to avoid detection
- **Firewall Rules**: Ensure scanning hosts can reach target networks

### Credential Security
- **Encryption**: All credentials encrypted at rest
- **Access Control**: Limit credential access to authorized users
- **Key Rotation**: Re-encrypt stored credentials with `rackd credentials rotate-key`
- **Audit Logging**: Monitor credential usage and access

### Best Practices
- **Least Privilege**: Use minimal required permissions for scanning
- **Network Segmentation**: Scan from appropriate network segments
- **Change Management**: Coordinate scans with network changes
- **Documentation**: Maintain records of scanning activities