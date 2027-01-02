// SPDX-License-Identifier: AGPL-3.0-or-later

// Package settings is a thin typed wrapper over the settings
// key-value table. Every value round-trips as JSON so scalars, lists,
// and structs share one storage shape.
//
// Callers stay away from the raw table and use the typed helpers here.
package settings

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/johnnybravo-xyz/suchi/core/asn"
	"github.com/johnnybravo-xyz/suchi/core/db"
)

// Well-known keys. Prefer these constants over raw strings so a rename
// is one grep away.
const (
	KeyLLMEndpointURL          = "llm.endpoint_url"
	KeyLLMModel                = "llm.model"
	KeyLLMSubscriptionProvider = "llm.subscription_provider"
	KeyLLMAPIKeySealed         = "llm.api_key_sealed"
	KeyLLMEgressAck            = "llm.egress_ack"
	KeyLLMDisabled             = "llm.disabled"
	KeyLLMSuggestionsEnabled   = "llm.suggestions_enabled"
	KeyLLMConfidence           = "llm.confidence_threshold"
	KeyResearchContext         = "llm.research_context_mode"
	KeyArchiveEnabled          = "classification.archive_enabled"
	KeyArchiveReview           = "classification.archive_review_threshold"
	KeyClassificationAutoApply = "classification.auto_apply"
	KeyArchiveAuto             = "classification.archive_auto_threshold"

	KeyBackupIntervalHours = "backup.interval_hours"
	KeyOCRLanguages        = "ocr.languages" // JSON array of ISO codes
	KeyVisionOCR           = "ocr.vision"
	KeyScanASNMode         = "scan.asn_mode"
	KeyScanASNPrefix       = "scan.asn_prefix"
	KeyScanSplitDPI        = "scan.split_dpi"

	KeyFSWatchDir     = "ingest.fs_watch_dir"
	KeyFSWatchOwnerID = "ingest.fs_watch_owner_id"
	KeyFSWatchSystem  = "ingest.fs_watch_system"
)

type ResearchContextMode string

const (
	ResearchContextFocused  ResearchContextMode = "focused"
	ResearchContextBalanced ResearchContextMode = "balanced"
	ResearchContextDetailed ResearchContextMode = "detailed"
)

func (mode ResearchContextMode) Valid() bool {
	switch mode {
	case ResearchContextFocused, ResearchContextBalanced, ResearchContextDetailed:
		return true
	default:
		return false
	}
}

// ResolveResearchContextMode reads the operator-owned retrieval preset. A
// missing, malformed, or obsolete value falls back to Balanced so a bad row
// can never enlarge or disable the evidence boundary.
func ResolveResearchContextMode(ctx context.Context, database *db.DB) ResearchContextMode {
	var mode ResearchContextMode
	if err := Get(ctx, database, KeyResearchContext, &mode); err != nil || !mode.Valid() {
		return ResearchContextBalanced
	}
	return mode
}

func SaveResearchContextMode(ctx context.Context, database *db.DB, mode ResearchContextMode) error {
	if !mode.Valid() {
		return fmt.Errorf("settings: invalid research context mode %q", mode)
	}
	return Set(ctx, database, KeyResearchContext, mode)
}

// ErrNotFound signals the key isn't present (distinct from a scan
// error). Callers can use errors.Is.
var ErrNotFound = errors.New("settings: key not found")

// Get reads a single setting into out (must be a pointer). Returns
// ErrNotFound when the key is absent — callers pick defaults.
func Get(ctx context.Context, database *db.DB, key string, out any) error {
	var payload string
	err := database.Read.QueryRowContext(ctx,
		`SELECT value_json FROM settings WHERE key = ?`, key).Scan(&payload)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrNotFound
	}
	if err != nil {
		return fmt.Errorf("read %s: %w", key, err)
	}
	if err := json.Unmarshal([]byte(payload), out); err != nil {
		return fmt.Errorf("unmarshal %s: %w", key, err)
	}
	return nil
}

func Set(ctx context.Context, database *db.DB, key string, value any) error {
	return SetMany(ctx, database, map[string]any{key: value})
}

// RawValue is an exact settings row snapshot used for compare-and-swap
// restoration after a runtime reload fails.
type RawValue struct {
	ValueJSON string
	UpdatedAt int64
	Present   bool
}

// SetMany writes all values in one transaction.
func SetMany(ctx context.Context, database *db.DB, values map[string]any) error {
	return database.WriteTx(ctx, func(tx *sql.Tx) error {
		_, err := SetManyInTx(ctx, tx, values, time.Now().Unix())
		return err
	})
}

// SnapshotInTx reads exact rows through the caller's writer transaction.
func SnapshotInTx(ctx context.Context, tx *sql.Tx, keys []string) (map[string]RawValue, error) {
	out := make(map[string]RawValue, len(keys))
	for _, key := range keys {
		var value RawValue
		err := tx.QueryRowContext(ctx,
			`SELECT value_json, updated_at FROM settings WHERE key = ?`, key,
		).Scan(&value.ValueJSON, &value.UpdatedAt)
		if errors.Is(err, sql.ErrNoRows) {
			out[key] = value
			continue
		}
		if err != nil {
			return nil, fmt.Errorf("snapshot %s: %w", key, err)
		}
		value.Present = true
		out[key] = value
	}
	return out, nil
}

// SetManyInTx validates JSON encoding before writing all values through the
// caller's transaction. The returned exact rows are the CAS expectation.
func SetManyInTx(
	ctx context.Context,
	tx *sql.Tx,
	values map[string]any,
	now int64,
) (map[string]RawValue, error) {
	payloads, keys, err := marshalValues(values)
	if err != nil {
		return nil, err
	}
	written := make(map[string]RawValue, len(keys))
	for _, key := range keys {
		if _, err := tx.ExecContext(ctx, `
				INSERT INTO settings (key, value_json, updated_at)
				VALUES (?, ?, ?)
				ON CONFLICT(key) DO UPDATE SET
					value_json = excluded.value_json,
					updated_at = excluded.updated_at
			`, key, payloads[key], now); err != nil {
			return nil, err
		}
		written[key] = RawValue{ValueJSON: payloads[key], UpdatedAt: now, Present: true}
	}
	return written, nil
}

// RestoreManyIfCurrent restores previous rows only when every current row
// still exactly matches the failed write. A concurrent successful save wins.
func RestoreManyIfCurrent(
	ctx context.Context,
	database *db.DB,
	expected map[string]RawValue,
	previous map[string]RawValue,
) (bool, error) {
	restored := false
	err := database.WriteTx(ctx, func(tx *sql.Tx) error {
		keys := make([]string, 0, len(expected))
		for key := range expected {
			keys = append(keys, key)
		}
		sort.Strings(keys)
		current, err := SnapshotInTx(ctx, tx, keys)
		if err != nil {
			return err
		}
		for _, key := range keys {
			if current[key] != expected[key] {
				return nil
			}
		}
		for _, key := range keys {
			before := previous[key]
			if !before.Present {
				if _, err := tx.ExecContext(ctx, `DELETE FROM settings WHERE key = ?`, key); err != nil {
					return err
				}
				continue
			}
			if _, err := tx.ExecContext(ctx, `
				INSERT INTO settings(key, value_json, updated_at)
				VALUES (?, ?, ?)
				ON CONFLICT(key) DO UPDATE SET
					value_json = excluded.value_json,
					updated_at = excluded.updated_at
			`, key, before.ValueJSON, before.UpdatedAt); err != nil {
				return err
			}
		}
		restored = true
		return nil
	})
	return restored, err
}

func marshalValues(values map[string]any) (map[string]string, []string, error) {
	payloads := make(map[string]string, len(values))
	keys := make([]string, 0, len(values))
	for key, value := range values {
		payload, err := json.Marshal(value)
		if err != nil {
			return nil, nil, fmt.Errorf("marshal %s: %w", key, err)
		}
		payloads[key] = string(payload)
		keys = append(keys, key)
	}
	sort.Strings(keys)
	return payloads, keys, nil
}

// Delete removes a key. No-op if absent.
func Delete(ctx context.Context, database *db.DB, key string) error {
	return database.WriteTx(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `DELETE FROM settings WHERE key = ?`, key)
		return err
	})
}

// ---------- SetupState — archive filing-tree onboarding ----------

// SetupState is the minimal state needed by archive setup reminders and the
// filing-tree configuration surface.
type SetupState struct {
	StartedAt            *int64   `json:"started_at,omitempty"` // first admin creation
	CurrentPreset        string   `json:"current_preset,omitempty"`
	CurrentPresetVersion int      `json:"-"`
	CurrentPresetSHA256  string   `json:"-"`
	CurrentPresetBuiltIn bool     `json:"current_preset_builtin,omitempty"`
	CurrentSetIDs        []string `json:"current_set_ids,omitempty"`
	FilingTreeChosen     bool     `json:"filing_tree_chosen"`
}

// LoadSetupState reads global onboarding progress and the selected system's tree.
func LoadSetupState(ctx context.Context, database *db.DB, systemID int64) (*SetupState, error) {
	s := &SetupState{}
	var startedAt sql.NullInt64
	if err := database.Read.QueryRowContext(ctx,
		`SELECT MIN(created_at) FROM users WHERE role = 'admin'`).Scan(&startedAt); err != nil {
		return nil, fmt.Errorf("read setup start: %w", err)
	}
	if startedAt.Valid && startedAt.Int64 > 0 {
		value := startedAt.Int64
		s.StartedAt = &value
	}
	var authoringJSON string
	if err := database.Read.QueryRowContext(ctx, `
		SELECT COALESCE(preset_id, ''),COALESCE(preset_version, 0),
		       COALESCE(preset_sha256, ''),COALESCE(authoring_json, '')
		FROM jd_systems WHERE id = ?`, systemID).
		Scan(&s.CurrentPreset, &s.CurrentPresetVersion, &s.CurrentPresetSHA256, &authoringJSON); err != nil {
		return nil, err
	}
	var authoring struct {
		SetIDs []string `json:"set_ids"`
	}
	if json.Unmarshal([]byte(authoringJSON), &authoring) == nil && authoring.SetIDs != nil {
		s.CurrentSetIDs = authoring.SetIDs
	} else {
		s.CurrentSetIDs = []string{}
	}
	chosen, err := FilingTreeChosen(ctx, database, systemID)
	if err != nil {
		return nil, err
	}
	s.FilingTreeChosen = chosen
	return s, nil
}

// FilingTreeChosen reports whether an operator has explicitly selected or
// built a tree in this system. The protected Inbox-only bootstrap does not count.
func FilingTreeChosen(ctx context.Context, database *db.DB, systemID int64) (bool, error) {
	var chosen bool
	if err := database.Read.QueryRowContext(ctx, `
		SELECT EXISTS(SELECT 1 FROM jd_categories WHERE system_id = ? AND system = 0)
		    OR EXISTS(SELECT 1 FROM jd_systems WHERE id = ? AND preset_id IS NOT NULL)
	`, systemID, systemID).Scan(&chosen); err != nil {
		return false, fmt.Errorf("read filing-tree choice: %w", err)
	}
	return chosen, nil
}

// ResolveAutoApply reads the host's inference policy from the same database
// snapshot as its eventual writes. Missing is the default; invalid is not.
func ResolveAutoApply(ctx context.Context, q policyReader) (bool, error) {
	return readPolicy(ctx, q, KeyClassificationAutoApply)
}

// ResolveLLMSuggestions governs metadata inference, not explicit automation questions.
func ResolveLLMSuggestions(ctx context.Context, q policyReader) (bool, error) {
	return readPolicy(ctx, q, KeyLLMSuggestionsEnabled)
}

type policyReader interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

func readPolicy(ctx context.Context, q policyReader, key string) (bool, error) {
	var payload string
	err := q.QueryRowContext(ctx, `SELECT value_json FROM settings WHERE key=?`, key).Scan(&payload)
	if errors.Is(err, sql.ErrNoRows) {
		return true, nil
	}
	if err != nil {
		return false, fmt.Errorf("read %s: %w", key, err)
	}
	switch strings.TrimSpace(payload) {
	case "true":
		return true, nil
	case "false":
		return false, nil
	default:
		return false, fmt.Errorf("%s must be a boolean", key)
	}
}

// ---------- resolvers — database defaults, explicit boot config wins ----------

// LLMConfig is the shape callers merge into their plugin config. Uses
// plain scalars so this package doesn't import plugins/*.
type LLMConfig struct {
	SubscriptionProvider string
	EndpointURL          string
	Model                string
	APIKey               string
	EgressAck            bool
	ConfidenceThreshold  float64
	// Disabled is persisted separately from EndpointURL so a web-managed
	// classifier can be turned off without erasing its setup.
	Disabled bool
}

// ArchiveClassifierConfig controls the local similar-document classifier.
// It is intentionally small: retrieval and supported fields are product
// behavior, while operators choose the candidate floor and automatic threshold.
type ArchiveClassifierConfig struct {
	Enabled         bool
	AutoThreshold   float64
	ReviewThreshold float64
}

func ResolveArchiveClassifierConfig(ctx context.Context, database *db.DB) ArchiveClassifierConfig {
	out := ArchiveClassifierConfig{Enabled: true, AutoThreshold: 0.9, ReviewThreshold: 0.5}
	var enabled bool
	if err := Get(ctx, database, KeyArchiveEnabled, &enabled); err == nil {
		out.Enabled = enabled
	}
	var automatic float64
	if err := Get(ctx, database, KeyArchiveAuto, &automatic); err == nil && automatic > 0 {
		out.AutoThreshold = automatic
	}
	var threshold float64
	if err := Get(ctx, database, KeyArchiveReview, &threshold); err == nil && threshold > 0 {
		out.ReviewThreshold = threshold
	}
	if automatic <= 0 && out.ReviewThreshold >= out.AutoThreshold {
		// Review-only installations could previously save a 0.90 floor.
		out.AutoThreshold = 0.95
	}
	return out
}

func SaveArchiveClassifierConfig(ctx context.Context, database *db.DB, cfg ArchiveClassifierConfig) error {
	return SetMany(ctx, database, map[string]any{
		KeyArchiveEnabled: cfg.Enabled,
		KeyArchiveAuto:    cfg.AutoThreshold,
		KeyArchiveReview:  cfg.ReviewThreshold,
	})
}

type SecretBox interface {
	Seal([]byte) ([]byte, error)
	Open([]byte) ([]byte, error)
}

type sealedSecret struct {
	Version    int    `json:"version"`
	Ciphertext []byte `json:"ciphertext"`
}

// LLMUpdates are committed with the model. Nil fields preserve saved values.
type LLMUpdates struct {
	APIKey         *string // An empty string stores an encrypted empty value.
	ArchiveEnabled *bool
	ArchiveAuto    *float64
	ArchiveReview  *float64
}

func SaveLLMConfig(ctx context.Context, database *db.DB, cfg LLMConfig, box SecretBox, updates LLMUpdates) error {
	values := map[string]any{
		KeyLLMSubscriptionProvider: cfg.SubscriptionProvider,
		KeyLLMEndpointURL:          cfg.EndpointURL,
		KeyLLMModel:                cfg.Model,
		KeyLLMEgressAck:            cfg.EgressAck,
		KeyLLMDisabled:             cfg.Disabled,
		KeyLLMConfidence:           cfg.ConfidenceThreshold,
	}
	if updates.ArchiveEnabled != nil {
		values[KeyArchiveEnabled] = *updates.ArchiveEnabled
	}
	if updates.ArchiveAuto != nil {
		values[KeyArchiveAuto] = *updates.ArchiveAuto
	}
	if updates.ArchiveReview != nil {
		values[KeyArchiveReview] = *updates.ArchiveReview
	}
	if updates.APIKey != nil {
		secret, err := sealLLMAPIKey(box, *updates.APIKey)
		if err != nil {
			return err
		}
		values[KeyLLMAPIKeySealed] = secret
	}
	return database.WriteTx(ctx, func(tx *sql.Tx) error {
		// Revoke in the same transaction so switching back cannot restore
		// consent. Rotating only the credential keeps the same destination.
		if _, err := tx.ExecContext(ctx, `
			DELETE FROM settings WHERE key = ? AND (
				? OR ? <> '' OR
				(SELECT json_extract(value_json, '$') FROM settings WHERE key = ?) IS NOT ? OR
				(SELECT json_extract(value_json, '$') FROM settings WHERE key = ?) IS NOT ?
			)`, KeyVisionOCR, cfg.Disabled, cfg.SubscriptionProvider,
			KeyLLMEndpointURL, cfg.EndpointURL, KeyLLMModel, cfg.Model); err != nil {
			return err
		}
		_, err := SetManyInTx(ctx, tx, values, time.Now().Unix())
		return err
	})
}

func sealLLMAPIKey(box SecretBox, apiKey string) (sealedSecret, error) {
	if box == nil {
		return sealedSecret{}, errors.New("settings: secret storage unavailable")
	}
	sealed, err := box.Seal([]byte(apiKey))
	if err != nil {
		return sealedSecret{}, fmt.Errorf("seal LLM API key: %w", err)
	}
	return sealedSecret{
		Version:    1,
		Ciphertext: sealed,
	}, nil
}

func openLLMAPIKey(box SecretBox, secret sealedSecret) (string, error) {
	if secret.Version != 1 || len(secret.Ciphertext) == 0 {
		return "", errors.New("settings: invalid sealed LLM API key")
	}
	if box == nil {
		return "", errors.New("settings: cannot open LLM API key without secret storage")
	}
	plaintext, err := box.Open(secret.Ciphertext)
	if err != nil {
		return "", fmt.Errorf("open LLM API key: %w", err)
	}
	return string(plaintext), nil
}

// VisionOCRConfig binds image consent to a specific endpoint and model.
type VisionOCRConfig struct {
	Target    string `json:"target"`
	AutoEmpty bool   `json:"auto_empty"`
}

func LoadVisionOCR(ctx context.Context, d *db.DB) (VisionOCRConfig, error) {
	var cfg VisionOCRConfig
	err := Get(ctx, d, KeyVisionOCR, &cfg)
	if errors.Is(err, ErrNotFound) {
		return VisionOCRConfig{}, nil
	}
	return cfg, err
}

func SaveVisionOCR(ctx context.Context, d *db.DB, cfg VisionOCRConfig) error {
	if cfg.Target == "" {
		return Delete(ctx, d, KeyVisionOCR)
	}
	return Set(ctx, d, KeyVisionOCR, cfg)
}

// ResolveLLMConfig starts with boot configuration and fills unconfigured
// fields from database settings. LoadFile promotes file values into the
// environment before this runs, so explicit file and environment values both
// remain authoritative.
func ResolveLLMConfig(ctx context.Context, database *db.DB, fb LLMConfig, box SecretBox) (LLMConfig, error) {
	out := fb
	if !envSet("LLM_ENDPOINT_URL") {
		if err := Get(ctx, database, KeyLLMSubscriptionProvider, &out.SubscriptionProvider); err != nil && !errors.Is(err, ErrNotFound) {
			return LLMConfig{}, err
		}
	}
	var s string
	if !envSet("LLM_ENDPOINT_URL") {
		if err := Get(ctx, database, KeyLLMEndpointURL, &s); err == nil && s != "" {
			out.EndpointURL = s
		}
	}
	s = ""
	if !envSet("LLM_MODEL") {
		if err := Get(ctx, database, KeyLLMModel, &s); err == nil && s != "" {
			out.Model = s
		}
	}
	if !envSet("LLM_API_KEY", "LLM_API_KEY_FILE") {
		var secret sealedSecret
		if err := Get(ctx, database, KeyLLMAPIKeySealed, &secret); err == nil {
			key, err := openLLMAPIKey(box, secret)
			if err != nil {
				return LLMConfig{}, err
			}
			out.APIKey = key
		} else if !errors.Is(err, ErrNotFound) {
			return LLMConfig{}, err
		}
	}
	if !envSet("LLM_EGRESS_ACK") {
		var b bool
		if err := Get(ctx, database, KeyLLMEgressAck, &b); err == nil {
			out.EgressAck = b
		}
	}
	if envSet("LLM_ENDPOINT_URL") {
		out.Disabled = out.EndpointURL == ""
	} else {
		var disabled bool
		if err := Get(ctx, database, KeyLLMDisabled, &disabled); err == nil {
			out.Disabled = disabled
		}
	}
	if !envSet("LLM_CONFIDENCE_THRESHOLD") {
		var confidence float64
		if err := Get(ctx, database, KeyLLMConfidence, &confidence); err == nil && confidence > 0 {
			out.ConfidenceThreshold = confidence
		}
	}
	if out.ConfidenceThreshold == 0 {
		out.ConfidenceThreshold = 0.7
	}
	return out, nil
}

func envSet(keys ...string) bool {
	for _, key := range keys {
		if _, ok := os.LookupEnv(key); ok {
			return true
		}
	}
	return false
}

// ScanConfig controls retained ASN-label analysis for future PDF processing
// jobs. Legacy disposable-separator enablement and token remain boot-only.
type ScanConfig struct {
	ASNMode   string
	ASNPrefix string
	SplitDPI  int
}

// ResolveScanConfig fills fields not pinned by the environment or config file
// from the database. Pinned values are read from the environment because file
// configuration is exported there at boot. Invalid values fail closed to the
// validated boot/default value rather than changing marker interpretation.
func ResolveScanConfig(ctx context.Context, database *db.DB, fb ScanConfig) ScanConfig {
	out := fb
	if !scanModeValid(out.ASNMode) {
		out.ASNMode = "off"
	}
	if asn.ValidatePrefix(out.ASNPrefix) != nil {
		out.ASNPrefix = "ASN"
	}
	if out.SplitDPI < 72 || out.SplitDPI > 600 {
		out.SplitDPI = 150
	}
	if raw, pinned := os.LookupEnv("SCAN_ASN_MODE"); pinned {
		if mode := strings.ToLower(raw); scanModeValid(mode) {
			out.ASNMode = mode
		}
	} else {
		var mode string
		if err := Get(ctx, database, KeyScanASNMode, &mode); err == nil && scanModeValid(mode) {
			out.ASNMode = mode
		}
	}
	if raw, pinned := os.LookupEnv("SCAN_ASN_PREFIX"); pinned {
		if asn.ValidatePrefix(raw) == nil {
			out.ASNPrefix = raw
		}
	} else {
		var prefix string
		if err := Get(ctx, database, KeyScanASNPrefix, &prefix); err == nil && asn.ValidatePrefix(prefix) == nil {
			out.ASNPrefix = prefix
		}
	}
	if raw, pinned := os.LookupEnv("SCAN_SPLIT_DPI"); pinned {
		if dpi, err := strconv.Atoi(raw); err == nil && dpi >= 72 && dpi <= 600 {
			out.SplitDPI = dpi
		}
	} else {
		var dpi int
		if err := Get(ctx, database, KeyScanSplitDPI, &dpi); err == nil && dpi >= 72 && dpi <= 600 {
			out.SplitDPI = dpi
		}
	}
	return out
}

// ScanPins reports which scan keys are pinned by the deployment environment
// or config file and therefore read-only through the admin settings API.
type ScanPins struct {
	Mode   bool
	Prefix bool
	DPI    bool
}

func (p ScanPins) Any() bool { return p.Mode || p.Prefix || p.DPI }

// PinnedScanKeys reports the scan keys exported into this process environment.
func PinnedScanKeys() ScanPins {
	return ScanPins{
		Mode:   envSet("SCAN_ASN_MODE"),
		Prefix: envSet("SCAN_ASN_PREFIX"),
		DPI:    envSet("SCAN_SPLIT_DPI"),
	}
}

func scanModeValid(mode string) bool {
	return mode == "off" || mode == "assign" || mode == "split"
}

// FSWatchConfig mirrors the filesystem watcher knobs that archive
// configuration can override. OwnerEmail exists only for the environment
// boundary; database-managed ownership is always OwnerID.
type FSWatchConfig struct {
	Dir        string
	OwnerEmail string
	OwnerID    int64
	System     string
	Recursive  bool
}

// ResolveFSWatchConfig fills fields not pinned by boot configuration from the
// database. The filesystem-watch supervisor calls it at boot and after saves.
func ResolveFSWatchConfig(ctx context.Context, database *db.DB, fb FSWatchConfig) FSWatchConfig {
	out := fb
	var s string
	if !envSet("INGEST_FS_DIR") {
		if err := Get(ctx, database, KeyFSWatchDir, &s); err == nil && s != "" {
			out.Dir = s
		}
	}
	if !envSet("INGEST_FS_OWNER_EMAIL") {
		var ownerID int64
		if err := Get(ctx, database, KeyFSWatchOwnerID, &ownerID); err == nil && ownerID > 0 {
			out.OwnerID = ownerID
			out.OwnerEmail = ""
		}
	}
	s = ""
	if !envSet("INGEST_FS_SYSTEM") {
		if err := Get(ctx, database, KeyFSWatchSystem, &s); err == nil {
			out.System = s
		}
	}
	return out
}

// RuntimePreferences are setup-owned values that affect long-running
// components. Durations stay typed here so callers cannot disagree about the
// stored hours-to-duration conversion.
type RuntimePreferences struct {
	BackupInterval time.Duration
	OCRLanguages   []string
}

// PreferencePins identifies the read-only values supplied at boot.
type PreferencePins struct {
	BackupInterval bool `json:"backup_interval_hours"`
	OCRLanguages   bool `json:"ocr_languages"`
}

// PinnedPreferenceKeys includes config-file keys exported at boot, even empty ones.
func PinnedPreferenceKeys() PreferencePins {
	return PreferencePins{
		BackupInterval: envSet("BACKUP_INTERVAL"),
		OCRLanguages:   envSet("OCR_LANGUAGES"),
	}
}

// ResolveRuntimePreferences fills values not pinned by boot configuration from
// setup. Zero stored backup hours disables backups; OCR always retains at least
// one language.
func ResolveRuntimePreferences(ctx context.Context, database *db.DB, fb RuntimePreferences) RuntimePreferences {
	out := RuntimePreferences{
		BackupInterval: fb.BackupInterval,
		OCRLanguages:   append([]string(nil), fb.OCRLanguages...),
	}
	pins := PinnedPreferenceKeys()
	if !pins.BackupInterval {
		var hours int
		if err := Get(ctx, database, KeyBackupIntervalHours, &hours); err == nil && hours >= 0 && hours <= 720 {
			out.BackupInterval = time.Duration(hours) * time.Hour
		}
	}
	if !pins.OCRLanguages {
		var languages []string
		if err := Get(ctx, database, KeyOCRLanguages, &languages); err == nil && len(languages) > 0 {
			out.OCRLanguages = append([]string(nil), languages...)
		}
	}
	if len(out.OCRLanguages) == 0 {
		out.OCRLanguages = []string{"eng"}
	}
	return out
}
