# Database Schema

Rackd uses SQLite as its embedded database with a comprehensive schema for managing devices, networks, IP addresses, and datacenter resources. This document details the core inventory and discovery tables, their indexes and foreign keys; other tables are listed in the overview. The migrations in `internal/storage/migrations.go` are the full definition.

## Database Backends

Rackd keeps its data in SQLite by default. Set `DATABASE_URL` to use PostgreSQL or MySQL 8 instead:

```bash
DATABASE_URL=postgres://rackd:secret@db.internal:5432/rackd?sslmode=require
DATABASE_URL=mysql://rackd:secret@db.internal:3306/rackd?tls=true
```

- The database must exist and be empty the first time; Rackd creates its tables and refuses a database that has other tables but no Rackd migration history.
- A PostgreSQL URL takes libpq's parameters (`sslmode`, `search_path` to use a schema other than `public`, and so on). A MySQL URL's query parameters are the Go MySQL driver's DSN parameters (`tls`, `timeout`, ...). Rackd stores times in UTC on every backend.
- Percent-encode special characters in the password (`@` as `%40`, `/` as `%2F`).
- Every command that opens the database (`rackd server`, `rackd migrate`, `rackd credentials rotate-key`, `rackd user reset-password`, `rackd user grant-admin`, `rackd audit`) reads `DATABASE_URL`; `--data-dir` is then not used for the database.
- `rackd backup`, scheduled backups and pre-migration backups copy a SQLite file, so they don't run on PostgreSQL or MySQL; see [Backup & Restore](backup.md#postgresql-and-mysql).
- Search matches differently on SQLite than on the database servers; see [Full-Text Search](fts.md).

### Moving an Existing Install

`rackd migrate copy` copies an existing SQLite database into an empty PostgreSQL or MySQL database:

1. Create the database and a user that can create tables in it.
2. Stop the Rackd server. Changes made while the copy runs would not be copied.
3. Run the copy. Set `DATABASE_URL` rather than passing `--to`, so the password stays out of your shell history and the process list:

   ```bash
   export DATABASE_URL=postgres://rackd:secret@db.internal:5432/rackd?sslmode=require
   rackd migrate copy --data-dir /var/lib/rackd          # shows what it will do
   rackd migrate copy --data-dir /var/lib/rackd --yes
   ```

4. Start the server with `DATABASE_URL` set. Keep the SQLite file until you are satisfied; the copy doesn't change it beyond applying pending migrations, after a backup.

The copy applies pending migrations to both databases, including those of extensions compiled into the binary, so the two schemas match. It then reads the whole SQLite database before writing anything, and stops with a list of what needs fixing when a value can't be stored in the target:

- text longer than its column (names, tokens and other indexed text hold at most 255 characters; ids 64);
- a NUL character, which PostgreSQL can't store;
- a time it can't read;
- a reference to a row that no longer exists, left from before foreign keys were enforced.

Nothing is written until the data passes. The rows are then copied in one transaction, and the row counts compared before it commits, so a failed copy leaves the target as it was and can be run again. The copy refuses a target that already holds Rackd data (anything beyond the roles, permissions and scan profiles a new database starts with) or tables that aren't Rackd's.

On MySQL, text comparisons ignore case, so two users, tags or names that differ only in case, which SQLite keeps apart, collide on a unique index. The copy then stops with MySQL's duplicate-entry error naming the value; rename one and run it again.

The rest of this document describes the SQLite schema; PostgreSQL and MySQL have the same tables and columns in their own types.

## SQLite Configuration

- **Engine**: SQLite with WAL (Write-Ahead Logging) mode
- **Foreign Keys**: Enabled (`PRAGMA foreign_keys=1`)
- **Connection Pool**: 8 connections; reads run concurrently, writes one at a time
- **File Location**: `{dataDir}/rackd.db` or `:memory:` for testing

## Schema Overview

Tables documented below:

- **Infrastructure**: `datacenters`, `networks`, `network_pools`, `pool_tags`
- **Devices**: `devices`, `addresses`, `tags`, `domains`
- **Relationships**: `device_relationships`
- **Discovery**: `discovered_devices`, `discovery_scans`, `discovery_rules`
- **System**: `xdal_migrations`, `schema_migrations` (legacy)

Other tables:

- **Discovery configuration**: `scan_profiles`, `scheduled_scans`, `credentials`, `ssh_host_keys`
- **Users and access**: `users`, `sessions`, `api_keys`, `roles`, `permissions`, `role_permissions`, `user_roles`
- **MCP OAuth**: `oauth_clients`, `oauth_authorization_codes`, `oauth_tokens`
- **Audit**: `audit_logs`
- **IPAM**: `conflicts`, `reservations`, `utilization_snapshots`
- **Webhooks**: `webhooks`, `webhook_deliveries`
- **Custom fields**: `custom_field_definitions`, `custom_field_values`
- **Circuits and NAT**: `circuits`, `nat_mappings`
- **DNS**: `dns_provider_configs`, `dns_zones`, `dns_records`
- **Search**: FTS5 tables `devices_fts`, `networks_fts`, `datacenters_fts` on SQLite; a substring match on PostgreSQL and MySQL; see [Full-Text Search](fts.md)

## Tables

### xdal_migrations

Tracks applied migrations, written by [xdal/pkg/migrate](https://github.com/martinsuchenak/xdal). Rackd's own schema uses the `core` namespace; extensions use their own.

| Column | Type | Constraints | Description |
|--------|------|-------------|-------------|
| namespace | TEXT | PRIMARY KEY (with version) | History namespace (`core` for Rackd) |
| version | TEXT | PRIMARY KEY (with namespace) | Migration version (timestamp format) |
| name | TEXT | NOT NULL | Migration name |
| checksum | TEXT | NOT NULL | Fingerprint used to detect renamed or edited migrations |
| applied_at | TIMESTAMP | NOT NULL | When the migration was applied (UTC) |
| duration_ms | INTEGER | NOT NULL | Execution time in milliseconds |
| dirty | BOOLEAN | NOT NULL | Set while a migration that cannot run in a transaction is in progress |

### schema_migrations

Legacy migration table written by Rackd v0.0.21 and earlier. Newer versions copy its rows into `xdal_migrations` on first start and no longer write to it; it is kept so an older binary can still open the database.

### datacenters

Physical datacenter locations.

| Column | Type | Constraints | Description |
|--------|------|-------------|-------------|
| id | TEXT | PRIMARY KEY | UUID identifier |
| name | TEXT | NOT NULL | Datacenter name |
| location | TEXT | | Physical location/address |
| description | TEXT | | Datacenter description |
| created_at | TIMESTAMP | DEFAULT CURRENT_TIMESTAMP | Creation timestamp |
| updated_at | TIMESTAMP | DEFAULT CURRENT_TIMESTAMP | Last update timestamp |

### networks

Network subnets and VLANs.

| Column | Type | Constraints | Description |
|--------|------|-------------|-------------|
| id | TEXT | PRIMARY KEY | UUID identifier |
| name | TEXT | NOT NULL | Network name |
| subnet | TEXT | NOT NULL | CIDR subnet (e.g., "192.168.1.0/24") |
| vlan_id | INTEGER | | VLAN ID (optional) |
| datacenter_id | TEXT | FOREIGN KEY → datacenters(id) | Associated datacenter |
| description | TEXT | | Network description |
| created_at | TIMESTAMP | DEFAULT CURRENT_TIMESTAMP | Creation timestamp |
| updated_at | TIMESTAMP | DEFAULT CURRENT_TIMESTAMP | Last update timestamp |

### network_pools

IP address pools within networks.

| Column | Type | Constraints | Description |
|--------|------|-------------|-------------|
| id | TEXT | PRIMARY KEY | UUID identifier |
| network_id | TEXT | NOT NULL, FOREIGN KEY → networks(id) ON DELETE CASCADE | Parent network |
| name | TEXT | NOT NULL | Pool name |
| start_ip | TEXT | NOT NULL | Starting IP address |
| end_ip | TEXT | NOT NULL | Ending IP address |
| description | TEXT | | Pool description |
| created_at | TIMESTAMP | DEFAULT CURRENT_TIMESTAMP | Creation timestamp |
| updated_at | TIMESTAMP | DEFAULT CURRENT_TIMESTAMP | Last update timestamp |

### pool_tags

Tags for network pools (many-to-many).

| Column | Type | Constraints | Description |
|--------|------|-------------|-------------|
| pool_id | TEXT | PRIMARY KEY, FOREIGN KEY → network_pools(id) ON DELETE CASCADE | Pool identifier |
| tag | TEXT | PRIMARY KEY | Tag name |

**Composite Primary Key**: (pool_id, tag)

### devices

Physical and virtual devices.

| Column | Type | Constraints | Description |
|--------|------|-------------|-------------|
| id | TEXT | PRIMARY KEY | UUID identifier |
| name | TEXT | NOT NULL | Device name |
| hostname | TEXT | DEFAULT '' | Device hostname |
| description | TEXT | | Device description |
| make_model | TEXT | | Manufacturer and model |
| os | TEXT | | Operating system |
| datacenter_id | TEXT | FOREIGN KEY → datacenters(id) | Associated datacenter |
| username | TEXT | | Default username for access |
| location | TEXT | | Physical location within datacenter |
| status | TEXT | NOT NULL, DEFAULT 'active' | Lifecycle status (planned, active, maintenance, decommissioned) |
| decommission_date | TIMESTAMP | | Decommission date (optional) |
| status_changed_at | TIMESTAMP | | Last status change |
| status_changed_by | TEXT | | ID of the user who made the last status change |
| created_at | TIMESTAMP | DEFAULT CURRENT_TIMESTAMP | Creation timestamp |
| updated_at | TIMESTAMP | DEFAULT CURRENT_TIMESTAMP | Last update timestamp |

### addresses

IP addresses assigned to devices.

| Column | Type | Constraints | Description |
|--------|------|-------------|-------------|
| id | TEXT | PRIMARY KEY | UUID identifier |
| device_id | TEXT | NOT NULL, FOREIGN KEY → devices(id) ON DELETE CASCADE | Associated device |
| ip | TEXT | NOT NULL | IP address |
| port | INTEGER | | Port number (optional) |
| type | TEXT | DEFAULT 'ipv4' | Address type (ipv4, ipv6, etc.) |
| label | TEXT | | Address label/description |
| network_id | TEXT | FOREIGN KEY → networks(id) | Associated network |
| switch_port | TEXT | | Physical switch port |
| pool_id | TEXT | FOREIGN KEY → network_pools(id) | Associated IP pool |

### tags

Device tags (many-to-many).

| Column | Type | Constraints | Description |
|--------|------|-------------|-------------|
| device_id | TEXT | PRIMARY KEY, FOREIGN KEY → devices(id) ON DELETE CASCADE | Device identifier |
| tag | TEXT | PRIMARY KEY | Tag name |

**Composite Primary Key**: (device_id, tag)

### domains

Domain names associated with devices (many-to-many).

| Column | Type | Constraints | Description |
|--------|------|-------------|-------------|
| device_id | TEXT | PRIMARY KEY, FOREIGN KEY → devices(id) ON DELETE CASCADE | Device identifier |
| domain | TEXT | PRIMARY KEY | Domain name |

**Composite Primary Key**: (device_id, domain)

### device_relationships

Relationships between devices (dependencies, connections, etc.).

| Column | Type | Constraints | Description |
|--------|------|-------------|-------------|
| parent_id | TEXT | PRIMARY KEY, FOREIGN KEY → devices(id) ON DELETE CASCADE | Parent device |
| child_id | TEXT | PRIMARY KEY, FOREIGN KEY → devices(id) ON DELETE CASCADE | Child device |
| type | TEXT | PRIMARY KEY, NOT NULL | Relationship type |
| created_at | TIMESTAMP | DEFAULT CURRENT_TIMESTAMP | Creation timestamp |
| notes | TEXT | DEFAULT '' | Free-text notes |

**Composite Primary Key**: (parent_id, child_id, type)

### discovered_devices

Devices found through network discovery.

| Column | Type | Constraints | Description |
|--------|------|-------------|-------------|
| id | TEXT | PRIMARY KEY | UUID identifier |
| ip | TEXT | NOT NULL | Discovered IP address |
| mac_address | TEXT | | MAC address (if available) |
| hostname | TEXT | | Discovered hostname |
| network_id | TEXT | FOREIGN KEY → networks(id) | Associated network |
| status | TEXT | DEFAULT 'unknown' | Device status |
| confidence | INTEGER | DEFAULT 0 | Discovery confidence level |
| os_guess | TEXT | | Operating system guess |
| vendor | TEXT | | Hardware vendor |
| open_ports | TEXT | | JSON array of open ports |
| services | TEXT | | JSON array of detected services |
| first_seen | TIMESTAMP | | First discovery timestamp |
| last_seen | TIMESTAMP | | Last seen timestamp |
| promoted_to_device_id | TEXT | FOREIGN KEY → devices(id) | If promoted to managed device |
| promoted_at | TIMESTAMP | | Promotion timestamp |
| created_at | TIMESTAMP | DEFAULT CURRENT_TIMESTAMP | Creation timestamp |
| updated_at | TIMESTAMP | DEFAULT CURRENT_TIMESTAMP | Last update timestamp |

### discovery_scans

Network discovery scan jobs.

| Column | Type | Constraints | Description |
|--------|------|-------------|-------------|
| id | TEXT | PRIMARY KEY | UUID identifier |
| network_id | TEXT | FOREIGN KEY → networks(id) | Target network |
| status | TEXT | DEFAULT 'pending' | Scan status |
| scan_type | TEXT | DEFAULT 'full' | Type of scan |
| total_hosts | INTEGER | DEFAULT 0 | Total hosts to scan |
| scanned_hosts | INTEGER | DEFAULT 0 | Hosts scanned so far |
| found_hosts | INTEGER | DEFAULT 0 | Active hosts found |
| progress_percent | REAL | DEFAULT 0 | Scan progress percentage |
| error_message | TEXT | | Error message if failed |
| started_at | TIMESTAMP | | Scan start time |
| completed_at | TIMESTAMP | | Scan completion time |
| created_at | TIMESTAMP | DEFAULT CURRENT_TIMESTAMP | Creation timestamp |
| updated_at | TIMESTAMP | DEFAULT CURRENT_TIMESTAMP | Last update timestamp |

### discovery_rules

Automated discovery rules for networks.

| Column | Type | Constraints | Description |
|--------|------|-------------|-------------|
| id | TEXT | PRIMARY KEY | UUID identifier |
| network_id | TEXT | UNIQUE, FOREIGN KEY → networks(id) | Target network |
| enabled | INTEGER | DEFAULT 1 | Rule enabled flag |
| scan_type | TEXT | DEFAULT 'full' | Type of scan to perform |
| interval_hours | INTEGER | DEFAULT 24 | Scan interval in hours |
| exclude_ips | TEXT | | JSON array of IPs to exclude |
| created_at | TIMESTAMP | DEFAULT CURRENT_TIMESTAMP | Creation timestamp |
| updated_at | TIMESTAMP | DEFAULT CURRENT_TIMESTAMP | Last update timestamp |

## Indexes

Performance indexes for common query patterns:

```sql
-- Device indexes
CREATE INDEX idx_devices_name ON devices(name);
CREATE INDEX idx_devices_datacenter ON devices(datacenter_id);
CREATE INDEX idx_devices_status ON devices(status);

-- Address indexes
CREATE INDEX idx_addresses_device ON addresses(device_id);
CREATE INDEX idx_addresses_ip ON addresses(ip);
CREATE INDEX idx_addresses_network_ip ON addresses(network_id, ip);
CREATE INDEX idx_addresses_pool ON addresses(pool_id);

-- Tag indexes
CREATE INDEX idx_tags_device ON tags(device_id);
CREATE INDEX idx_pool_tags_pool ON pool_tags(pool_id);

-- Domain indexes
CREATE INDEX idx_domains_device ON domains(device_id);

-- Network indexes
CREATE INDEX idx_networks_datacenter ON networks(datacenter_id);
CREATE INDEX idx_network_pools_network ON network_pools(network_id);

-- Discovery indexes
CREATE INDEX idx_discovered_devices_network ON discovered_devices(network_id);
CREATE INDEX idx_discovered_devices_ip ON discovered_devices(ip);
CREATE UNIQUE INDEX idx_discovered_devices_network_ip ON discovered_devices(network_id, ip);
CREATE INDEX idx_discovered_devices_promoted ON discovered_devices(promoted_to_device_id);
CREATE INDEX idx_discovery_scans_network ON discovery_scans(network_id);

-- Relationship indexes
CREATE INDEX idx_device_relationships_parent ON device_relationships(parent_id);
CREATE INDEX idx_device_relationships_child ON device_relationships(child_id);
```

## Foreign Key Relationships

```
datacenters
├── networks (datacenter_id)
└── devices (datacenter_id)

networks
├── network_pools (network_id) [CASCADE DELETE]
├── addresses (network_id)
├── discovered_devices (network_id)
├── discovery_scans (network_id)
└── discovery_rules (network_id)

network_pools
├── pool_tags (pool_id) [CASCADE DELETE]
└── addresses (pool_id)

devices
├── addresses (device_id) [CASCADE DELETE]
├── tags (device_id) [CASCADE DELETE]
├── domains (device_id) [CASCADE DELETE]
├── device_relationships (parent_id) [CASCADE DELETE]
├── device_relationships (child_id) [CASCADE DELETE]
└── discovered_devices (promoted_to_device_id)
```

## Migrations

Core migrations come in two tracks. The legacy track in `internal/storage/migrations.go` (namespace `core`, starting with `20240120080000_initial_schema`) is the SQLite history up to November 2026 and no longer changes. The portable track in `internal/storage/baseline.go` (namespace `schema`) starts with a baseline that builds the same schema on PostgreSQL and MySQL; on SQLite it is only recorded. New schema changes go in the portable track. Pending migrations run on server start (or with `rackd migrate run`); on an existing database Rackd takes a pre-migration backup first.

`rackd migrate status --data-dir <dir>` lists the applied and pending migrations, and `rackd migrate rollback` reverts them; see the [CLI reference](cli-reference.md#rackd-migrate) and [Backup & Restore](backup.md).

## Data Types and Constraints

### UUID Generation
- Primary keys use UUIDv7 (time-ordered) when available
- Falls back to UUIDv4 for compatibility
- Generated by `newUUID()` function

### Timestamps
- All timestamps stored as UTC
- Uses SQLite's `CURRENT_TIMESTAMP` for defaults
- Application manages `updated_at` fields

### NULL Handling
- Optional foreign keys use `sql.NullString`
- Optional integers use `sql.NullInt64`
- Empty strings converted to NULL for consistency

### JSON Fields
- `open_ports` and `services` in `discovered_devices`
- `exclude_ips` in `discovery_rules`
- Stored as TEXT, parsed by application

## Performance Considerations

### Connection Pool
- A file database gets a pool of 8 connections. In WAL mode, SQLite runs reads concurrently with each other and with one write.
- Writes still run one at a time. A connection waits up to 5 seconds (`busy_timeout`) for the write lock before failing with "database is locked".
- Transactions start with `BEGIN IMMEDIATE`, so a transaction that reads and then writes takes the write lock first, instead of failing to upgrade its lock while another connection writes.
- An in-memory database (`:memory:`) is private to one connection, so it keeps a single connection.
- Connection lifetime: 1 hour

### Query Optimization
- Indexes on all foreign keys
- Composite indexes for multi-column queries
- EXPLAIN QUERY PLAN used for optimization

### Data Limits
- IP pool enumeration capped at 65,536 addresses
- Large subnet calculations capped at /12 (1M addresses)
- Discovery scan results paginated

## Backup and Recovery

### WAL Mode Benefits
- Continuous backup possible
- Better crash recovery
- Reduced lock contention

### Backup Strategy
- Use `rackd backup`: it writes a consistent single-file snapshot with `VACUUM INTO`, safe while the server runs, and verifies it
- Don't copy `rackd.db` with `cp` while the server runs; the main file and the `-wal` file change independently
- See [Backup & Restore](backup.md)

## Security Considerations

### SQL Injection Prevention
- All queries use parameterized statements
- No dynamic SQL construction
- Input validation at application layer

### Data Integrity
- Foreign key constraints enforced
- Transaction-based operations
- Cascade deletes for cleanup

### Access Control
- File-system level permissions
- No built-in user authentication
- Application-level authorization