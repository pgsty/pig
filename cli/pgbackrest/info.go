package pgbackrest

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"sort"
	"strings"
	"time"

	"pig/internal/utils"
)

// ============================================================================
// JSON Parsing Structures for pgBackRest info --output=json
// ============================================================================

// PgBackRestInfo represents the top-level JSON array element from pgbackrest info
type PgBackRestInfo struct {
	Archive []ArchiveInfo `json:"archive"`
	Backup  []BackupInfo  `json:"backup"`
	Cipher  string        `json:"cipher"`
	DB      []DBInfo      `json:"db"`
	Name    string        `json:"name"`
	Repo    []RepoInfo    `json:"repo"`
	Status  StatusInfo    `json:"status"`
}

// MissingStanza classifies the native status shared by info, list and context.
func (s StatusInfo) MissingStanza() bool {
	return s.Code != 0 && isStanzaNotFoundMessage(s.Message)
}

// ArchiveInfo represents WAL archive information
type ArchiveInfo struct {
	Database DBRef  `json:"database"`
	ID       string `json:"id"`
	Max      string `json:"max"`
	Min      string `json:"min"`
}

// BackupInfo represents a single backup entry
type BackupInfo struct {
	Annotation map[string]string `json:"annotation"`
	Archive    BackupArchive     `json:"archive"`
	Backrest   BackrestVersion   `json:"backrest"`
	Database   DBRef             `json:"database"`
	Error      bool              `json:"error"`
	Info       BackupSizeInfo    `json:"info"`
	Label      string            `json:"label"`
	LSN        LSNRange          `json:"lsn"`
	Prior      *string           `json:"prior"`
	Reference  []string          `json:"reference"`
	Timestamp  TimestampRange    `json:"timestamp"`
	Type       string            `json:"type"`
}

// BackupArchive represents the WAL segment range for a backup
type BackupArchive struct {
	Start string `json:"start"`
	Stop  string `json:"stop"`
}

// BackrestVersion represents pgbackrest version info
type BackrestVersion struct {
	Format  int    `json:"format"`
	Version string `json:"version"`
}

// DBRef represents a database reference
type DBRef struct {
	ID      int `json:"id"`
	RepoKey int `json:"repo-key"`
}

// BackupSizeInfo represents backup size information
type BackupSizeInfo struct {
	Delta      int64          `json:"delta"`
	Repository RepositoryInfo `json:"repository"`
	Size       int64          `json:"size"`
}

// RepositoryInfo represents repository-specific size info
type RepositoryInfo struct {
	Delta    int64 `json:"delta"`
	DeltaMap int64 `json:"delta-map"`
	Size     int64 `json:"size"`
	SizeMap  int64 `json:"size-map"`
}

// LSNRange represents a start/stop LSN range
type LSNRange struct {
	Start string `json:"start"`
	Stop  string `json:"stop"`
}

// TimestampRange represents start/stop timestamps (Unix epoch)
type TimestampRange struct {
	Start int64 `json:"start"`
	Stop  int64 `json:"stop"`
}

// DBInfo represents database information
type DBInfo struct {
	ID       int    `json:"id"`
	RepoKey  int    `json:"repo-key"`
	SystemID int64  `json:"system-id"`
	Version  string `json:"version"`
}

// RepoInfo represents repository status
type RepoInfo struct {
	Cipher string         `json:"cipher"`
	Key    int            `json:"key"`
	Status RepoStatusInfo `json:"status"`
}

// RepoStatusInfo represents repository status details
type RepoStatusInfo struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

// StatusInfo represents overall status
type StatusInfo struct {
	Code    int        `json:"code"`
	Lock    LockStatus `json:"lock"`
	Message string     `json:"message"`
}

// LockStatus represents lock status for backup/restore
type LockStatus struct {
	Backup  LockHeld `json:"backup"`
	Restore LockHeld `json:"restore"`
}

// LockHeld represents whether a lock is held
type LockHeld struct {
	Held bool `json:"held"`
}

// ============================================================================
// Info Command Implementation
// ============================================================================

// InfoOptions holds options for the info command.
type InfoOptions struct {
	Output string // Output format: text, json (passed to pgbackrest)
	Set    string // Specific backup set to show
	Raw    bool   // Raw output mode (pass through pgbackrest output)
}

func fetchInfoJSON(effCfg *Config, set string) (string, []PgBackRestInfo, error) {
	args := []string{"--output=json", "--log-level-console=error"}
	if set != "" {
		args = append(args, "--set="+set)
	}
	raw, err := runPgBackRestStdout(effCfg, "info", args)
	if err != nil {
		return "", nil, commandFailure("info", err)
	}
	var infos []PgBackRestInfo
	if err := json.Unmarshal([]byte(raw), &infos); err != nil {
		return raw, nil, errInvalidInfoJSON
	}
	return raw, infos, nil
}

func LoadInfo(cfg *Config, set string) ([]PgBackRestInfo, error) {
	effCfg, err := GetEffectiveConfig(cfg)
	if err != nil {
		return nil, err
	}
	_, infos, err := fetchInfoJSON(effCfg, set)
	return infos, err
}

// Info keeps native raw output separate from the human-readable report.
// A successful info query may describe an unhealthy stanza. Report its
// status without treating it as a failed pgBackRest process.
func Info(cfg *Config, opts *InfoOptions) error {
	if opts == nil {
		opts = &InfoOptions{}
	}
	if opts.Raw {
		effCfg, err := GetEffectiveConfig(cfg)
		if err != nil {
			return err
		}
		var args []string
		if opts.Output != "" {
			args = append(args, "--output="+opts.Output)
		}
		if opts.Set != "" {
			args = append(args, "--set="+opts.Set)
		}
		return RunPgBackRestRaw(effCfg, "info", args, true)
	}

	records, err := LoadInfo(cfg, opts.Set)
	if errors.Is(err, errInvalidInfoJSON) {
		// The old text fallback printed the unparsed response, which can
		// contain private diagnostics. Only --raw should return such bytes.
		utils.PrintWarn("Cannot display pgBackRest info. Use 'pig pb info --raw' to inspect the native response.")
		return nil
	}
	if err != nil {
		return err
	}
	var b strings.Builder
	for i := range records {
		printDetailedInfo(&b, &records[i])
	}
	_, err = fmt.Print(b.String())
	return err
}

// printDetailedInfo prints detailed backup information for a stanza
func printDetailedInfo(b *strings.Builder, info *PgBackRestInfo) {
	// Print stanza header with encryption info
	fmt.Fprintf(b, "Stanza: %s", info.Name)
	if info.Cipher != "" && info.Cipher != "none" {
		fmt.Fprintf(b, " (encrypted: %s)", info.Cipher)
	}
	b.WriteByte('\n')

	// Print status
	statusIcon := "✓"
	if info.Status.Code != 0 {
		statusIcon = "✗"
	}
	fmt.Fprintf(b, "Status: %s %s\n", statusIcon, info.Status.Message)

	// Print DB info
	if len(info.DB) > 0 {
		db := info.DB[0]
		fmt.Fprintf(b, "Database: PostgreSQL %s (system-id: %d)\n", db.Version, db.SystemID)
	}

	// No backups case
	if len(info.Backup) == 0 {
		if info.Status.Code == 0 {
			fmt.Fprintln(b, "\nNo backups available.")
		}
		return
	}

	// Sort backups by start timestamp (ascending)
	backups := make([]BackupInfo, len(info.Backup))
	copy(backups, info.Backup)
	sort.Slice(backups, func(i, j int) bool {
		return backups[i].Timestamp.Start < backups[j].Timestamp.Start
	})

	// Get first and last backups
	firstBackup := backups[0]
	lastBackup := backups[len(backups)-1]
	firstBackupTime := time.Unix(firstBackup.Timestamp.Start, 0)
	lastBackupTime := time.Unix(lastBackup.Timestamp.Stop, 0)

	// 1. Print WAL archive range
	if len(info.Archive) > 0 {
		b.WriteByte('\n')
		fmt.Fprintln(b, "WAL Archive:")
		for _, archive := range info.Archive {
			if archive.Min == archive.Max {
				fmt.Fprintf(b, "  %s\n", archive.Min)
			} else {
				fmt.Fprintf(b, "  %s - %s\n", archive.Min, archive.Max)
			}
		}
	}

	// 2. Print LSN range from backups (PostgreSQL style with leading zeros)
	b.WriteByte('\n')
	fmt.Fprintln(b, "LSN Range:")
	fmt.Fprintf(b, "  Start: %s (from: %s)\n", formatLSNPadded(firstBackup.LSN.Start), firstBackup.Label)
	fmt.Fprintf(b, "  Stop:  %s (from: %s)\n", formatLSNPadded(lastBackup.LSN.Stop), lastBackup.Label)

	// 3. Calculate and print recovery window
	windowDuration := lastBackupTime.Sub(firstBackupTime)

	// Calculate max label width for alignment
	maxLabelLen := len(firstBackup.Label)
	if len(lastBackup.Label) > maxLabelLen {
		maxLabelLen = len(lastBackup.Label)
	}

	b.WriteByte('\n')
	fmt.Fprintf(b, "Recovery Window: %s\n", formatDurationCompactLong(windowDuration))
	fmt.Fprintf(b, "  First Backup: %-*s  %s   %s\n",
		maxLabelLen, firstBackup.Label,
		firstBackupTime.UTC().Format("2006-01-02 15:04:05"),
		formatLocalTimePITRQuoted(firstBackupTime))
	fmt.Fprintf(b, "  Last  Backup: %-*s  %s   %s\n",
		maxLabelLen, lastBackup.Label,
		lastBackupTime.UTC().Format("2006-01-02 15:04:05"),
		formatLocalTimePITRQuoted(lastBackupTime))

	// 4. Print backup list table
	b.WriteByte('\n')
	printBackupTable(b, backups)
}

// formatLocalTimePITR formats time in local timezone with ISO format for PITR
// Format: 2025-01-01 12:00:00+08
func formatLocalTimePITR(t time.Time) string {
	local := t.Local()
	_, offset := local.Zone()
	return local.Format("2006-01-02 15:04:05") + utils.FormatTimezoneOffset(offset)
}

// formatLocalTimePITRQuoted formats time in local timezone with quotes for PITR
// Format: "2025-01-01 12:00:00+08"
func formatLocalTimePITRQuoted(t time.Time) string {
	return fmt.Sprintf("\"%s\"", formatLocalTimePITR(t))
}

// formatDurationCompactLong formats duration in compact but readable form
// Format: 1d 5h 46m
func formatDurationCompactLong(d time.Duration) string {
	days := int(d.Hours() / 24)
	hours := int(d.Hours()) % 24
	mins := int(d.Minutes()) % 60

	var parts []string
	if days > 0 {
		parts = append(parts, fmt.Sprintf("%dd", days))
	}
	if hours > 0 {
		parts = append(parts, fmt.Sprintf("%dh", hours))
	}
	if mins > 0 || len(parts) == 0 {
		parts = append(parts, fmt.Sprintf("%dm", mins))
	}
	return strings.Join(parts, " ")
}

// formatLSNPadded formats LSN with leading zeros preserved (PostgreSQL style)
// Input: "0/3000028" -> Output: "0/03000028" (padded to 8 hex chars after /)
func formatLSNPadded(lsn string) string {
	parts := strings.Split(lsn, "/")
	if len(parts) != 2 {
		return lsn
	}
	// Pad each part: first part to at least 1 char, second part to 8 chars
	return fmt.Sprintf("%s/%08s", parts[0], parts[1])
}

// printBackupTable prints a formatted table of backups
func printBackupTable(out *strings.Builder, backups []BackupInfo) {
	// Calculate max widths for dynamic columns
	maxNameLen := 11 // "Backup Name"
	maxPriorLen := 5 // "Prior"
	for _, b := range backups {
		if len(b.Label) > maxNameLen {
			maxNameLen = len(b.Label)
		}
		if b.Prior != nil && len(*b.Prior) > maxPriorLen {
			maxPriorLen = len(*b.Prior)
		}
	}

	// Print header with dynamic column widths
	fmt.Fprintf(out, "%-4s  %-*s  %-*s  %2s  %5s  %5s  %5s  %-22s  %-22s  %-23s  %s\n",
		"Type", maxNameLen, "Backup Name", maxPriorLen, "Prior", "Δt", "Size", "Data", "Repo", "Start", "Stop", "LSN Range", "WAL")
	fmt.Fprintf(out, "%-4s  %-*s  %-*s  %2s  %5s  %5s  %5s  %-22s  %-22s  %-23s  %s\n",
		"----", maxNameLen, strings.Repeat("-", maxNameLen), maxPriorLen, strings.Repeat("-", maxPriorLen),
		"--", "-----", "----", "----", strings.Repeat("-", 22), strings.Repeat("-", 22), strings.Repeat("-", 23), "---")

	for _, b := range backups {
		// Format type (full uppercase name)
		typeStr := "?"
		switch b.Type {
		case "full":
			typeStr = "FULL"
		case "diff":
			typeStr = "DIFF"
		case "incr":
			typeStr = "INCR"
		}

		// Prior (full, no truncation)
		prior := "-"
		if b.Prior != nil && *b.Prior != "" {
			prior = *b.Prior
		}

		// Format duration (compact)
		duration := time.Duration(b.Timestamp.Stop-b.Timestamp.Start) * time.Second
		durationStr := formatDurationCompact(duration)

		// Format sizes (compact, 1 decimal max)
		sizeStr := formatBytesCompact(b.Info.Size)
		deltaDataStr := formatBytesCompact(b.Info.Delta)
		deltaRepoStr := formatBytesCompact(b.Info.Repository.Delta)

		// Format start/stop times (local, PITR format)
		startTime := time.Unix(b.Timestamp.Start, 0)
		stopTime := time.Unix(b.Timestamp.Stop, 0)
		startStr := formatLocalTimePITR(startTime)
		stopStr := formatLocalTimePITR(stopTime)

		// Format LSN range (padded, PostgreSQL style, using " - " separator)
		lsnStart := formatLSNPadded(b.LSN.Start)
		lsnStop := formatLSNPadded(b.LSN.Stop)
		lsnRange := lsnStart
		if lsnStop != "" && lsnStop != lsnStart {
			lsnRange = fmt.Sprintf("%s - %s", lsnStart, lsnStop)
		}

		// Format WAL (full segment name, show start only if start==stop)
		walStr := b.Archive.Start
		if b.Archive.Stop != "" && b.Archive.Stop != b.Archive.Start {
			walStr = fmt.Sprintf("%s - %s", b.Archive.Start, b.Archive.Stop)
		}

		fmt.Fprintf(out, "%-4s  %-*s  %-*s  %2s  %5s  %5s  %5s  %-22s  %-22s  %-23s  %s\n",
			typeStr, maxNameLen, b.Label, maxPriorLen, prior, durationStr, sizeStr, deltaDataStr, deltaRepoStr, startStr, stopStr, lsnRange, walStr)
	}
}

// formatDurationCompact formats duration in very compact form (e.g., "1s", "2m", "1h")
func formatDurationCompact(d time.Duration) string {
	if d < time.Second {
		return "<1s"
	}
	if d < time.Minute {
		return fmt.Sprintf("%ds", int(d.Seconds()))
	}
	if d < time.Hour {
		mins := int(d.Minutes())
		secs := int(d.Seconds()) % 60
		if secs == 0 {
			return fmt.Sprintf("%dm", mins)
		}
		return fmt.Sprintf("%dm%d", mins, secs)
	}
	hours := int(d.Hours())
	mins := int(d.Minutes()) % 60
	if mins == 0 {
		return fmt.Sprintf("%dh", hours)
	}
	return fmt.Sprintf("%dh%d", hours, mins)
}

// formatBytesCompact formats bytes in compact form with max 1 decimal
func formatBytesCompact(bytes int64) string {
	const (
		KB = 1024
		MB = KB * 1024
		GB = MB * 1024
		TB = GB * 1024
	)

	switch {
	case bytes >= TB:
		v := float64(bytes) / TB
		if v >= 10 {
			return fmt.Sprintf("%.0fT", v)
		}
		return fmt.Sprintf("%.1fT", v)
	case bytes >= GB:
		v := float64(bytes) / GB
		if v >= 10 {
			return fmt.Sprintf("%.0fG", v)
		}
		return fmt.Sprintf("%.1fG", v)
	case bytes >= MB:
		v := float64(bytes) / MB
		if v >= 10 {
			return fmt.Sprintf("%.0fM", v)
		}
		return fmt.Sprintf("%.1fM", v)
	case bytes >= KB:
		v := float64(bytes) / KB
		if v >= 10 {
			return fmt.Sprintf("%.0fK", v)
		}
		return fmt.Sprintf("%.1fK", v)
	default:
		return fmt.Sprintf("%dB", bytes)
	}
}

// LsOptions holds options for the ls command.
type LsOptions struct {
	Type string // List type: backup, repo, stanza
}

// Ls preserves native pgbackrest info output and its exit status for the
// default listing. Only explicit machine formats request a JSON report.
func Ls(cfg *Config, opts *LsOptions) error {
	typ, err := normalizeLsType(opts)
	if err != nil {
		return err
	}
	if typ == "backup" {
		effCfg, err := GetEffectiveConfig(cfg)
		if err != nil {
			return err
		}
		return RunPgBackRest(effCfg, "info", nil, true)
	}
	data, err := configuredList(cfg, typ)
	if err != nil {
		return err
	}
	var b strings.Builder
	switch typ {
	case "repo":
		if len(data.Repositories) == 0 {
			_, err = fmt.Fprintln(os.Stderr, "No repositories configured")
			return err
		}
		const format = "%-8s %-8s %s\n"
		fmt.Fprintf(&b, format, "REPO", "TYPE", "PATH/ENDPOINT")
		fmt.Fprintf(&b, format, "----", "----", "-------------")
		for _, repo := range data.Repositories {
			fmt.Fprintf(&b, format, repo.Name, repo.Type, repoDisplayLocation(repo))
		}
	case "stanza":
		if len(data.Stanzas) == 0 {
			_, err = fmt.Fprintln(os.Stderr, "No stanzas configured")
			return err
		}
		const format = "%-15s %-25s %s\n"
		fmt.Fprintf(&b, format, "STANZA", "PG PATH", "PG PORT")
		fmt.Fprintf(&b, format, "------", "-------", "-------")
		for _, st := range data.Stanzas {
			fmt.Fprintf(&b, format, st.Name, st.PGPath, st.PGPort)
		}
	}
	_, err = fmt.Print(b.String())
	return err
}

var errInvalidInfoJSON = errors.New("pgbackrest info returned invalid JSON")
