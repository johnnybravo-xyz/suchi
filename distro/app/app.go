// SPDX-License-Identifier: AGPL-3.0-or-later

// Package app assembles the compiled Suchi server.
package app

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"strings"
	"sync/atomic"
	"time"

	"github.com/johnnybravo-xyz/suchi/core/api"
	"github.com/johnnybravo-xyz/suchi/core/approvals"
	"github.com/johnnybravo-xyz/suchi/core/audit"
	"github.com/johnnybravo-xyz/suchi/core/auth"
	"github.com/johnnybravo-xyz/suchi/core/automations"
	"github.com/johnnybravo-xyz/suchi/core/backup"
	"github.com/johnnybravo-xyz/suchi/core/blob"
	"github.com/johnnybravo-xyz/suchi/core/config"
	suchicrypto "github.com/johnnybravo-xyz/suchi/core/crypto"
	"github.com/johnnybravo-xyz/suchi/core/db"
	migrations "github.com/johnnybravo-xyz/suchi/core/db/migrations"
	"github.com/johnnybravo-xyz/suchi/core/httpx"
	"github.com/johnnybravo-xyz/suchi/core/i18n"
	"github.com/johnnybravo-xyz/suchi/core/ingest/emailwatch"
	"github.com/johnnybravo-xyz/suchi/core/ingest/emailwatch/oauth"
	"github.com/johnnybravo-xyz/suchi/core/ingest/fswatch"
	"github.com/johnnybravo-xyz/suchi/core/jd"
	"github.com/johnnybravo-xyz/suchi/core/jd/systems"
	"github.com/johnnybravo-xyz/suchi/core/jobs"
	"github.com/johnnybravo-xyz/suchi/core/lang"
	"github.com/johnnybravo-xyz/suchi/core/netutil"
	"github.com/johnnybravo-xyz/suchi/core/pipeline/httpocr"
	"github.com/johnnybravo-xyz/suchi/core/pipeline/postingest"
	"github.com/johnnybravo-xyz/suchi/core/pipeline/visionocr"
	"github.com/johnnybravo-xyz/suchi/core/render/view"
	"github.com/johnnybravo-xyz/suchi/core/rescan"
	"github.com/johnnybravo-xyz/suchi/core/settings"
	"github.com/johnnybravo-xyz/suchi/core/trash"
	"github.com/johnnybravo-xyz/suchi/distro/demo"
	"github.com/johnnybravo-xyz/suchi/distro/internal/diagnostics"
	pluginapi "github.com/johnnybravo-xyz/suchi/plugin-api"
	llmclassifier "github.com/johnnybravo-xyz/suchi/plugins/llm-classifier"
	localauth "github.com/johnnybravo-xyz/suchi/plugins/local-auth"
	oidcauth "github.com/johnnybravo-xyz/suchi/plugins/oidc"
)

// Options composes the public application with compiled migration sets,
// automation actions, native routes and durable subscribers. Config must be
// resolved (normally with config.Load) before Run. The caller owns signals,
// logging setup and build identity. Extension code is trusted; registration is
// fixed before workers or HTTP requests start.
type Options struct {
	Config        config.Config
	Log           *slog.Logger
	BuildVersion  string
	BuildRevision string
	// PipelineProposalVersions is tagged release policy; zero per kind creates
	// no new reminder and positive values must not exceed compiled revisions.
	PipelineProposalVersions rescan.Versions
	MigrationSets            []db.MigrationSet
	Actions                  []automations.ActionDefinition
	Configure                func(*Services) error
}

// Services is the small boot-time surface available to a compiled
// distribution. Configure may add native HTTP routes and durable job
// subscribers before any worker or listener starts.
type Services struct {
	DB        *db.DB
	Mux       *http.ServeMux
	Jobs      *jobs.Dispatcher
	Approvals *approvals.Engine
	Actions   *automations.Registry
	Log       *slog.Logger
}

func accountEmailChangeMode(cfg *config.Config, p *pluginapi.Principal) string {
	if cfg == nil || p == nil || p.Kind != "user" || cfg.DemoMode ||
		(cfg.DevMode && strings.EqualFold(p.Email, localauth.DevAdminEmail)) {
		return api.EmailChangeModeDisabled
	}
	if cfg.OIDCIssuerURL != "" {
		return api.EmailChangeModeOIDC
	}
	return api.EmailChangeModePassword
}

// HasSealedCredentials reports whether generating a replacement archive key
// would strand credentials. Used by startup and read-only diagnostics.
func HasSealedCredentials(ctx context.Context, d *db.DB) (bool, error) {
	var sealed bool
	err := d.Read.QueryRowContext(ctx, `
		SELECT EXISTS (SELECT 1 FROM decryption_passwords)
		    OR EXISTS (SELECT 1 FROM email_accounts WHERE length(sealed_secret) > 0)
		    OR EXISTS (SELECT 1 FROM local_auth_totp)
		    OR EXISTS (SELECT 1 FROM settings WHERE key GLOB 'llm.*_sealed')
	`).Scan(&sealed)
	return sealed, err
}

func archiveKey(ctx context.Context, d *db.DB, path string) (*suchicrypto.AEADKey, error) {
	key, err := suchicrypto.LoadKey(path)
	if !errors.Is(err, os.ErrNotExist) {
		return key, err
	}
	sealed, err := HasSealedCredentials(ctx, d)
	if err != nil {
		return nil, err
	}
	if sealed {
		return nil, errors.New("sealed credentials exist; restore the original DECRYPT_KEY_FILE from backup")
	}
	return suchicrypto.LoadOrCreateKey(path)
}

// Run assembles and serves Suchi until ctx is cancelled or startup/serving fails.
// With no extension options it runs the community application.
func Run(ctx context.Context, opts Options) error {
	if opts.Log == nil {
		return errors.New("app.Run: logger required")
	}
	cfgValue := opts.Config
	cfg := &cfgValue
	log := opts.Log
	pipelineVersions := rescan.Versions{
		OCR:     postingest.PipelineVersionOCR,
		LLM:     llmclassifier.PipelineVersionLLM,
		Content: postingest.PipelineVersionContent,
	}
	if err := rescan.ValidateProposalVersions(opts.PipelineProposalVersions, pipelineVersions); err != nil {
		return fmt.Errorf("app.Run: pipeline proposal policy: %w", err)
	}
	log.Info("main.rescan.policy",
		"ocr_version", opts.PipelineProposalVersions.OCR,
		"llm_version", opts.PipelineProposalVersions.LLM,
		"content_version", opts.PipelineProposalVersions.Content,
	)
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	seen := make(map[string]bool, len(opts.MigrationSets))
	for _, set := range opts.MigrationSets {
		if seen[set.Component] {
			return fmt.Errorf("app.Run: duplicate migration component %q", set.Component)
		}
		seen[set.Component] = true
	}
	if err := os.MkdirAll(cfg.DataDir, 0o750); err != nil {
		log.Error("main.datadir.mkdir", "err", err.Error())
		return fmt.Errorf("main.datadir.mkdir: %w", err)
	}
	log.Info("main.datadir", "path", cfg.DataDir)
	if mode, exposed, err := DataDirExposed(cfg.DataDir); err != nil {
		log.Warn("main.datadir.permissions", "path", cfg.DataDir, "err", err.Error())
	} else if exposed {
		log.Warn("main.datadir.permissions", "path", cfg.DataDir, "mode", fmt.Sprintf("%04o", mode),
			"detail", "other accounts on this host can reach the archive; run chmod o-rwx on DATA_DIR")
	}

	d, err := db.Open(ctx, cfg.DataDir+"/suchi.db")
	if err != nil {
		log.Error("main.db.open", "err", err.Error())
		return fmt.Errorf("main.db.open: %w", err)
	}
	defer func() { cancel(); _ = d.Close() }()

	targetSchemaVersion := db.StableSchemaVersion
	if err := migrations.Prepare(ctx, d, log); err != nil {
		log.Error("main.migrate", "err", err.Error())
		return fmt.Errorf("main.migrate: %w", err)
	}

	for _, set := range opts.MigrationSets {
		if err := db.MigrateSet(ctx, d, set, log); err != nil {
			log.Error("main.migrate_set", "component", set.Component, "err", err)
			return err
		}
	}
	actions, err := automations.NewRegistry(append(automations.BuiltinActions(), opts.Actions...))
	if err != nil {
		log.Error("main.automations.registry", "err", err)
		return err
	}

	// Repair every system independently before starting intake.
	systemIDs, err := systems.IDs(ctx, d.Read)
	if err != nil {
		log.Error("main.systems", "err", err)
		return fmt.Errorf("main.systems: %w", err)
	}
	for _, systemID := range systemIDs {
		mode, err := jd.Mode(ctx, d, systemID)
		if err != nil {
			log.Error("main.jd.mode", "err", err)
			return fmt.Errorf("main.jd.mode: %w", err)
		}
		if err := jd.EnsureBootstrapTree(ctx, d, log, mode, systemID); err != nil {
			log.Error("main.jd.ensure", "err", err)
			return fmt.Errorf("main.jd.ensure: %w", err)
		}
	}

	// Missing optional tools degrade formats without blocking startup.
	reportToolAvailability(log)

	decryptKey, err := archiveKey(ctx, d, cfg.DecryptKeyPath)
	if err != nil {
		log.Error("main.decrypt_key.load", "path", cfg.DecryptKeyPath, "err", err.Error())
		return fmt.Errorf("main.decrypt_key.load: %w", err)
	}
	cookieSecure := strings.HasPrefix(strings.ToLower(cfg.PublicURL), "https://")
	var reloadFSWatch func(context.Context) error
	emailChangeModeFor := func(p *pluginapi.Principal) string {
		return accountEmailChangeMode(cfg, p)
	}
	la, err := localauth.NewWithOptions(ctx, d, log, cookieSecure, cfg.DemoMode, localauth.Options{
		DisableSetup: cfg.OIDCIssuerURL != "",
		SecretKey:    decryptKey,
		PublicURL:    cfg.PublicURL,
	})
	if err != nil {
		log.Error("main.localauth.new", "err", err.Error())
		return fmt.Errorf("main.localauth.new: %w", err)
	}

	// Dev credentials are allowed only in an isolated local auth mode.
	if cfg.DevMode {
		if cfg.DemoMode {
			log.Error("main.dev.refused",
				"reason", "dev-mode and demo-mode are mutually exclusive",
				"remediation", "unset SUCHI_DEV or SUCHI_DEMO_MODE to boot")
			return errors.New("main.dev.refused: dev-mode and demo-mode are mutually exclusive")
		}
		if cfg.OIDCIssuerURL != "" {
			log.Error("main.dev.refused",
				"reason", "OIDC is configured; dev-mode is single-auth-path only",
				"remediation", "unset OIDC_ISSUER_URL or SUCHI_DEV to boot")
			return errors.New("main.dev.refused: OIDC is configured; dev-mode is single-auth-path only")
		}
		if !isLocalPublicURL(cfg.PublicURL) {
			log.Error("main.dev.refused",
				"reason", "PublicURL is not local; dev-mode overwrites admin creds and would be a full takeover in a real environment",
				"public_url", cfg.PublicURL,
				"remediation", "point PUBLIC_URL at localhost / 127.0.0.1 / 10.0.0.0/8 / 172.16.0.0/12 / 192.168.0.0/16 / *.local")
			return errors.New("main.dev.refused: PublicURL is not local; dev-mode overwrites admin creds and would be a full takeover in a real environment")
		}
		listenAddr, err := secureDevListenAddr(cfg.ListenAddr, cfg.PublicURL, cfg.DevAllowLAN)
		if err != nil {
			log.Error("main.dev.refused",
				"reason", err.Error(),
				"listen_addr", cfg.ListenAddr,
				"remediation", "use loopback, or set LISTEN_ADDR to one private IP plus SUCHI_DEV_ALLOW_LAN=1 for physical-device testing")
			return fmt.Errorf("main.dev.refused: %w", err)
		}
		if listenAddr != cfg.ListenAddr {
			log.Warn("main.dev.listener_narrowed", "configured", cfg.ListenAddr, "effective", listenAddr)
			cfg.ListenAddr = listenAddr
		}
		if err := la.EnsureDevAdmin(ctx, localauth.DevAdminEmail, localauth.DevAdminPassword); err != nil {
			log.Error("main.dev.ensure_admin", "err", err.Error())
			return fmt.Errorf("main.dev.ensure_admin: %w", err)
		}
		base := strings.TrimRight(cfg.PublicURL, "/")
		log.Warn("main.dev.ready",
			"email", localauth.DevAdminEmail,
			"password", localauth.DevAdminPassword,
			"browser", fmt.Sprintf("open %s/login and sign in with the above", base),
			"curl_token", fmt.Sprintf(
				`curl -X POST %s/api/token/ -H 'Accept: application/json' -H 'Content-Type: application/json' -d '{"email":"%s","password":"%s"}'`,
				base, localauth.DevAdminEmail, localauth.DevAdminPassword))
		audit.Log(ctx, d, log, audit.Event{
			Action:     "dev_admin.provision",
			ObjectKind: "user",
			After: map[string]any{
				"email":  localauth.DevAdminEmail,
				"source": "SUCHI_DEV",
			},
		})
	} else if err := la.RefuseEnabledDevAdmin(ctx); err != nil {
		log.Error("main.dev_admin.refused",
			"reason", err.Error(),
			"remediation", "disable dev@suchi.local or use a different DATA_DIR before starting without SUCHI_DEV=1")
		return fmt.Errorf("main.dev_admin.refused: %w", err)
	}

	// OIDC must inspect bearer tokens before local cookie/token auth.
	authChain := &auth.Chain{
		Authenticators: []pluginapi.Authenticator{},
	}

	var oa *oidcauth.Plugin
	if cfg.OIDCIssuerURL != "" {
		oa, err = oidcauth.New(ctx, oidcauth.Config{
			IssuerURL:    cfg.OIDCIssuerURL,
			ClientID:     cfg.OIDCClientID,
			ClientSecret: cfg.OIDCClientSecret,
			PublicURL:    cfg.PublicURL,
			AdminEmail:   cfg.AdminEmail,
			CookieSecure: cookieSecure,
			IssueSession: la.IssueSession,
			PrepareSession: func(r *http.Request) (oidcauth.PreparedSession, error) {
				return la.PrepareSession(r)
			},
			EmailSyncAllowed: func(p *pluginapi.Principal) bool {
				return emailChangeModeFor(p) == api.EmailChangeModeOIDC
			},
		}, d, log)
		if err != nil {
			log.Error("main.oidc.new", "err", err.Error())
			return fmt.Errorf("main.oidc.new: %w", err)
		}
		authChain.Authenticators = append(authChain.Authenticators, oa)
	}
	authChain.Authenticators = append(authChain.Authenticators, la)

	// Keep anonymous demo auth last so it cannot shadow a real principal.
	var demoAnon *demo.AnonAuthenticator
	if cfg.DemoMode {
		demoAnon, err = demo.NewAnonAuthenticator(cfg.DataDir)
		if err != nil {
			log.Error("main.demo.anon.new", "err", err.Error())
			return fmt.Errorf("main.demo.anon.new: %w", err)
		}
		authChain.Authenticators = append(authChain.Authenticators, demoAnon)
	}

	cas, err := blob.New(cfg.DataDir)
	if err != nil {
		log.Error("main.cas", "err", err.Error())
		return fmt.Errorf("main.cas: %w", err)
	}

	renderer, err := view.New(d, cas, cfg.DataDir+"/rendered", log)
	if err != nil {
		log.Error("main.view.new", "err", err.Error())
		return fmt.Errorf("main.view.new: %w", err)
	}
	// Render recovery is best effort; normal processing can continue.
	if err := renderer.Reconcile(ctx); err != nil {
		log.Warn("main.view.reconcile", "err", err.Error())
	}
	trashService, err := trash.New(d, cfg.DataDir+"/rendered", log)
	if err != nil {
		log.Error("main.trash.new", "err", err.Error())
		return fmt.Errorf("main.trash.new: %w", err)
	}

	// Stored LLM settings fill fields not pinned by file or environment.
	envLLM := settings.LLMConfig{
		EndpointURL:         cfg.LLMEndpointURL,
		Model:               cfg.LLMModel,
		APIKey:              cfg.LLMAPIKey,
		EgressAck:           cfg.LLMEgressAck,
		ConfidenceThreshold: cfg.LLMConfidenceThreshold,
	}
	resolvedLLM, err := settings.ResolveLLMConfig(ctx, d, envLLM, decryptKey)
	if err != nil {
		log.Error("main.llm.settings", "err", err.Error())
		return fmt.Errorf("main.llm.settings: %w", err)
	}
	// Register a disabled shell even when no endpoint is configured. Its stable
	// handler lets the setup API activate the classifier without a restart.
	subscriptions := llmclassifier.NewSubscriptions(d, decryptKey)
	subscriptionConnected := func(ctx context.Context, id string) bool {
		provider, ok := subscriptions.Provider(id)
		return ok && provider.Connected(ctx)
	}
	llm := llmclassifier.NewDisabled(log)
	if !resolvedLLM.Disabled && (resolvedLLM.SubscriptionProvider == "" || subscriptionConnected(ctx, resolvedLLM.SubscriptionProvider)) {
		configured, err := llmclassifier.New(llmclassifier.Config{
			Subscriptions:        subscriptions,
			SubscriptionProvider: resolvedLLM.SubscriptionProvider,
			EndpointURL:          resolvedLLM.EndpointURL,
			Model:                resolvedLLM.Model,
			APIKey:               resolvedLLM.APIKey,
			EgressAck:            resolvedLLM.EgressAck,
			ConfidenceThreshold:  resolvedLLM.ConfidenceThreshold,
			Timeout:              cfg.LLMTimeout,
		}, log)
		if err != nil {
			log.Error("main.llm.new", "err", err.Error())
			return fmt.Errorf("main.llm.new: %w", err)
		}
		if configured != nil {
			llm = configured
		}
	} else {
		log.Info("llm-classifier.disabled", "reason", "disabled in settings")
	}
	runtimePrefs := settings.ResolveRuntimePreferences(ctx, d, settings.RuntimePreferences{
		BackupInterval: cfg.BackupInterval,
		OCRLanguages:   cfg.OCRLanguages,
	})
	var liveOCRLanguages atomic.Value
	liveOCRLanguages.Store(append([]string(nil), runtimePrefs.OCRLanguages...))
	resolveScanSplit := func(rctx context.Context) (postingest.ScanSplit, error) {
		fresh := settings.ResolveScanConfig(rctx, d, settings.ScanConfig{
			ASNMode: cfg.ScanASNMode, ASNPrefix: cfg.ScanASNPrefix, SplitDPI: cfg.ScanSplitDPI,
		})
		effectiveToken := strings.TrimSpace(cfg.ScanSplitToken)
		if effectiveToken == "" {
			effectiveToken = "SUCHI-SPLIT"
		}
		if fresh.ASNMode != "off" && cfg.ScanSplitEnabled &&
			strings.HasPrefix(effectiveToken, fresh.ASNPrefix) {
			return postingest.ScanSplit{}, fmt.Errorf(
				"legacy separator token %q starts with ASN prefix %q",
				effectiveToken, fresh.ASNPrefix,
			)
		}
		return postingest.ScanSplit{
			Enabled:   cfg.ScanSplitEnabled,
			Token:     effectiveToken,
			DPI:       fresh.SplitDPI,
			ASNMode:   fresh.ASNMode,
			ASNPrefix: fresh.ASNPrefix,
		}, nil
	}
	runtimeScanSplit, err := resolveScanSplit(ctx)
	if err != nil {
		return fmt.Errorf("main.scan.settings: %w", err)
	}
	var liveScanSplit atomic.Value
	liveScanSplit.Store(runtimeScanSplit)

	// Include the resolved settings-backed LLM endpoint in the egress log.
	llmEgressEndpoint := resolveLLMEgressEndpoint(resolvedLLM, llm.Enabled(), subscriptions)
	egress, egressErr := diagnostics.EnumerateEgress(ctx, d, cfg, llmEgressEndpoint)
	if egressErr != nil {
		log.Warn("main.egress.enumerate_failed", "err", egressErr.Error())
	}
	logEgressSurface(log, egress)
	// Register durable outbox subscribers before starting the dispatcher.
	disp := jobs.New(d, log)

	// The chain is empty until a detector plugin registers.
	langChain := lang.NewChain(log)

	if runtimeScanSplit.ASNMode != "off" {
		log.Info("main.scan_asn.enabled",
			"mode", runtimeScanSplit.ASNMode,
			"prefix", runtimeScanSplit.ASNPrefix,
			"dpi", runtimeScanSplit.DPI)
	}

	apiSrv, err := api.New(d, cas, trashService, actions, log)
	if err != nil {
		log.Error("main.api.new", "err", err.Error())
		return fmt.Errorf("main.api.new: %w", err)
	}
	apiSrv.LLMAEAD = decryptKey
	apiSrv.ActiveVisionModel = func() (visionocr.Options, bool) {
		c := llm.Config()
		if c.SubscriptionProvider != "" {
			return visionocr.Options{Model: c.Model}, true
		}
		if c.EndpointURL == "" {
			return visionocr.Options{}, false
		}
		return visionocr.Options{
			Endpoint: strings.TrimRight(c.EndpointURL, "/") + "/chat/completions",
			Model:    c.Model,
			APIKey:   c.APIKey,
		}, false
	}
	// File and environment changes bypass the settings save transaction.
	consent, err := settings.LoadVisionOCR(ctx, d)
	if err != nil {
		return fmt.Errorf("load Vision OCR consent: %w", err)
	}
	if active, subscription := apiSrv.ActiveVisionModel(); consent.Target != "" && (subscription || active.Target() != consent.Target) {
		if err := settings.Delete(ctx, d, settings.KeyVisionOCR); err != nil {
			return fmt.Errorf("clear stale Vision OCR consent: %w", err)
		}
	}

	disp.Register(postingest.New(
		d, cas, actions, log,
		postingest.WithLanguages(runtimePrefs.OCRLanguages),
		postingest.WithLanguageState(func() []string {
			return liveOCRLanguages.Load().([]string)
		}),
		postingest.WithLanguageChain(langChain),
		postingest.WithRenderer(renderer),
		postingest.WithLLMClassifierState(llm.Enabled),
		postingest.WithContentLimits(postingest.ContentLimits{
			PDF:    cfg.PdfMaxContentBytes,
			AnyDoc: cfg.AnyDocMaxContentBytes,
			DjVu:   cfg.DjvuMaxContentBytes,
		}),
		postingest.WithOCREngines(cfg.OCREngines),
		postingest.WithVisionOCR(apiSrv.ResolveVisionOCR),
		postingest.WithHTTPOCR(httpocr.Options{
			Endpoint: cfg.OCRHTTPURL, APIKey: cfg.OCRHTTPAPIKey, Timeout: cfg.OCRHTTPTimeout,
		}),
		postingest.WithScanBlank(postingest.ScanBlank{
			Enabled:            cfg.ScanBlankRemoval,
			WhitenessThreshold: cfg.ScanBlankWhitenessThreshold,
		}),
		postingest.WithScanSplit(runtimeScanSplit),
		postingest.WithScanSplitState(func() postingest.ScanSplit {
			return liveScanSplit.Load().(postingest.ScanSplit)
		}),
		postingest.WithDecrypt(postingest.Decrypt{
			Key:           decryptKey,
			PasswordsFile: cfg.IngestPasswordsFile,
		}),
		postingest.WithPreConsume(cfg.PreConsumeScript),
	))
	disp.Register(llmclassifier.NewHandler(llm, d, log))
	disp.Register(view.NewHandler(renderer))
	if err := configureTaxonomyIndex(ctx, d, disp, log, cfg.DataDir+"/rendered"); err != nil {
		log.Error("taxonomy.index.startup", "err", err)
		return fmt.Errorf("taxonomy.index.startup: %w", err)
	}
	// The API uses the same approvals engine as the outbox subscriber.
	apvEngine := approvals.New(d, log)
	disp.Register(approvals.NewSubscriber(apvEngine))
	if err := apvEngine.EnsureSweepScheduled(ctx); err != nil {
		log.Warn("approvals.sweep.schedule_failed", "err", err.Error())
	}
	apvEngine.RegisterHandler(rescan.NewHandler(d))
	apvEngine.SetAssigneeResolver(approvals.AdminAssigneeResolver{Engine: apvEngine, Log: log})
	for _, systemID := range systemIDs {
		if err := apvEngine.EnsureDef(ctx, systemID, approvals.DocumentChangeSlug, approvals.DocumentChangeSpec(), nil); err != nil {
			log.Warn("main.document_change.seed", "system_id", systemID, "err", err)
		}
		if err := apvEngine.EnsureDef(ctx, systemID, rescan.ProposalSlug, rescan.ProposalSpec(), nil); err != nil {
			log.Warn("main.rescan.seed", "system_id", systemID, "err", err)
		} else if err := rescan.EnsureProposals(ctx, d, systemID, apvEngine, opts.PipelineProposalVersions); err != nil {
			log.Warn("main.rescan.detect", "system_id", systemID, "err", err)
		}
	}
	if _, err := apvEngine.ReconcileDocumentChanges(ctx); err != nil {
		log.Warn("main.document_change.reconcile", "err", err)
	}
	backupScheduler := backup.NewScheduler(backup.Config{
		DataDir:            cfg.DataDir,
		Interval:           runtimePrefs.BackupInterval,
		Keep:               cfg.BackupKeep,
		AuditRetentionDays: cfg.AuditRetentionDays,
	})

	envFSWatch := settings.FSWatchConfig{
		Dir:        cfg.IngestFSDir,
		OwnerEmail: cfg.IngestFSOwnerEmail,
		System:     cfg.IngestFSSystem,
		Recursive:  cfg.IngestFSRecursive,
	}
	resolveFSWatcher := func(rctx context.Context) (fswatch.Config, string, error) {
		fresh := settings.ResolveFSWatchConfig(rctx, d, envFSWatch)
		ownerID := fresh.OwnerID
		ownerEmail := strings.ToLower(strings.TrimSpace(fresh.OwnerEmail))
		var err error
		switch {
		case ownerID > 0:
			err = d.Read.QueryRowContext(rctx,
				`SELECT email FROM users WHERE id = ? AND disabled = 0`, ownerID,
			).Scan(&ownerEmail)
		case ownerEmail != "":
			err = d.Read.QueryRowContext(rctx,
				`SELECT id, email FROM users WHERE email = ? AND disabled = 0`, ownerEmail,
			).Scan(&ownerID, &ownerEmail)
		}
		if errors.Is(err, sql.ErrNoRows) {
			return fswatch.Config{}, "", fmt.Errorf("%w: configured owner", fswatch.ErrOwnerNotFound)
		}
		if err != nil {
			return fswatch.Config{}, "", fmt.Errorf("resolve filesystem watcher owner: %w", err)
		}
		return fswatch.Config{
			Dir: fresh.Dir, OwnerID: ownerID, System: fresh.System,
			Recursive: fresh.Recursive, MaxBytes: cfg.BodyLimit,
		}, ownerEmail, nil
	}
	fsSupervisor := fswatch.NewSupervisor(ctx, d, cas, disp, log)
	reloadFSWatch = func(rctx context.Context) error {
		fresh, _, err := resolveFSWatcher(rctx)
		if err != nil {
			return err
		}
		return fsSupervisor.Reload(rctx, fresh)
	}

	// The mail supervisor runs one worker per enabled database account.
	var msalScopes []string
	if s := strings.TrimSpace(cfg.IngestIMAPOAuthScopesMicrosoft); s != "" {
		for _, p := range strings.Split(s, ",") {
			if v := strings.TrimSpace(p); v != "" {
				msalScopes = append(msalScopes, v)
			}
		}
	}
	activeOAuthID := strings.TrimSpace(cfg.IngestIMAPOAuthClientIDMicrosoft)
	if !oauth.UsableClientID(activeOAuthID) {
		activeOAuthID = oauth.DefaultClientID
	}
	msalManager, err := oauth.NewManager(activeOAuthID, msalScopes)
	if err != nil {
		log.Error("emailwatch.oauth.init_failed", "err", err)
		return fmt.Errorf("emailwatch.oauth.init_failed: %w", err)
	}
	if !msalManager.Ready() {
		log.Warn("emailwatch.oauth.disabled",
			"reason", "project Microsoft OAuth registration has not been planted")
	}
	sup := emailwatch.NewSupervisor(emailwatch.Config{
		MaxAttachBytes: 0, // 0 = DefaultMaxAttach
	}, d, cas, disp, decryptKey, msalManager, log)

	m := httpx.NewMetrics()
	catalogs, err := i18n.NewRegistry(log)
	if err != nil {
		return fmt.Errorf("load i18n: %w", err)
	}

	mux := http.NewServeMux()
	if err := registerBaseRoutes(mux, cfg, d, cas, m, la, oa, catalogs, targetSchemaVersion, log); err != nil {
		log.Error("main.routes", "err", err.Error())
		return fmt.Errorf("main.routes: %w", err)
	}

	tlsConfig, pairingPin, err := listenerTLS(cfg)
	if err != nil {
		return err
	}
	apiSrv.MobilePairingCertSHA256 = pairingPin
	apiSrv.PublicURL = cfg.PublicURL
	apiSrv.Catalogs = catalogs
	apiSrv.SharePublicURL = cfg.SharePublicURL
	apiSrv.BuildVersion, apiSrv.BuildRevision = opts.BuildVersion, opts.BuildRevision
	apiSrv.Approvals = apvEngine
	apiSrv.WithDeviceOCRMinConfidence(cfg.DeviceOCRMinConfidence)
	apiSrv.PasswordHasher = localauth.HashPassword
	apiSrv.PasswordVerifier = localauth.VerifyPassword
	apiSrv.PasswordWorkBusy = localauth.PasswordWorkBusy
	apiSrv.VerifySecondFactor = la.VerifySecondFactor
	apiSrv.PrepareBrowserSession = func(r *http.Request) (api.PreparedBrowserSession, error) {
		return la.PrepareSession(r)
	}
	apiSrv.EmailChangeModeFor = emailChangeModeFor
	apiSrv.SubscriptionProvider = func(id string) (settings.SubscriptionProvider, bool) {
		provider, ok := subscriptions.Provider(id)
		if !ok {
			return nil, false
		}
		return subscriptionSettingsProvider{SubscriptionProvider: provider, disconnect: func(rctx context.Context) error {
			if err := provider.Disconnect(rctx); err != nil {
				return err
			}
			if llm.Config().SubscriptionProvider == id {
				llm.Disable()
			}
			return nil
		}}, true
	}
	apiSrv.ChatEnabled = llm.Enabled
	apiSrv.ChatRuntimeInfo = llm.RuntimeInfo
	apiSrv.ChatCompletion = func(rctx context.Context, system string, messages []api.ChatCompletionMessage, maxTokens int) (string, error) {
		pluginMessages := make([]llmclassifier.CompletionMessage, len(messages))
		for i, message := range messages {
			pluginMessages[i] = llmclassifier.CompletionMessage{Role: message.Role, Content: message.Content}
		}
		return llm.CompleteJSON(rctx, system, pluginMessages, maxTokens)
	}
	apiSrv.RuntimePreferencesReader = func(rctx context.Context) (api.RuntimePreferencesStatus, error) {
		fresh := settings.ResolveRuntimePreferences(rctx, d, settings.RuntimePreferences{
			BackupInterval: cfg.BackupInterval, OCRLanguages: cfg.OCRLanguages,
		})
		return api.RuntimePreferencesStatus{
			BackupIntervalHours: int(fresh.BackupInterval / time.Hour),
			OCRLanguages:        fresh.OCRLanguages,
			OCREngines:          cfg.OCREngines,
		}, nil
	}
	apiSrv.RuntimePreferencesReloader = func(rctx context.Context) error {
		fresh := settings.ResolveRuntimePreferences(rctx, d, settings.RuntimePreferences{
			BackupInterval: cfg.BackupInterval, OCRLanguages: cfg.OCRLanguages,
		})
		liveOCRLanguages.Store(append([]string(nil), fresh.OCRLanguages...))
		backupScheduler.Update(backup.Config{
			DataDir: cfg.DataDir, Interval: fresh.BackupInterval,
			Keep: cfg.BackupKeep, AuditRetentionDays: cfg.AuditRetentionDays,
		})
		return nil
	}
	apiSrv.ScanSettingsReader = func(context.Context) (api.ScanSettingsStatus, error) {
		fresh := liveScanSplit.Load().(postingest.ScanSplit)
		return api.ScanSettingsStatus{
			ASNMode: fresh.ASNMode, ASNPrefix: fresh.ASNPrefix, SplitDPI: fresh.DPI,
		}, nil
	}
	apiSrv.ScanSettingsReloader = func(rctx context.Context) error {
		fresh, err := resolveScanSplit(rctx)
		if err != nil {
			return err
		}
		liveScanSplit.Store(fresh)
		log.Info("main.scan_asn.reloaded",
			"mode", fresh.ASNMode, "prefix", fresh.ASNPrefix, "dpi", fresh.DPI)
		return nil
	}
	apiSrv.FSWatchSettingsReader = func(rctx context.Context) (api.FSWatchSettingsStatus, error) {
		fresh, ownerEmail, err := resolveFSWatcher(rctx)
		if err != nil {
			return api.FSWatchSettingsStatus{}, err
		}
		if fresh.System == "" {
			system, err := systems.Get(rctx, d.Read, systems.DefaultID)
			if err != nil {
				return api.FSWatchSettingsStatus{}, err
			}
			fresh.System = system.Code
		}
		return api.FSWatchSettingsStatus{
			Dir: fresh.Dir, OwnerEmail: ownerEmail, System: fresh.System, Recursive: fresh.Recursive,
		}, nil
	}
	apiSrv.FSWatchReloader = reloadFSWatch
	apiSrv.LLMStatusReader = func(rctx context.Context) (api.LLMSettingsStatus, error) {
		fresh, err := settings.ResolveLLMConfig(rctx, d, envLLM, decryptKey)
		if err != nil {
			return api.LLMSettingsStatus{}, err
		}
		enabled := !fresh.Disabled && (fresh.EndpointURL != "" || fresh.SubscriptionProvider != "")
		runtimeCfg := llm.Config()
		active := enabled && llm.Enabled() &&
			runtimeCfg.SubscriptionProvider == fresh.SubscriptionProvider &&
			(fresh.SubscriptionProvider != "" || runtimeCfg.EndpointURL == fresh.EndpointURL) &&
			runtimeCfg.Model == fresh.Model &&
			(fresh.SubscriptionProvider != "" || runtimeCfg.APIKey == fresh.APIKey) &&
			runtimeCfg.EgressAck == fresh.EgressAck &&
			runtimeCfg.ConfidenceThreshold == fresh.ConfidenceThreshold
		selectedProvider := fresh.SubscriptionProvider
		if selectedProvider == "" {
			selectedProvider = llmclassifier.OpenAIChatGPT
		}
		connected := subscriptionConnected(rctx, selectedProvider)
		mode := "local"
		if fresh.SubscriptionProvider != "" {
			mode = "subscription"
			if !connected {
				active = false
			}
		} else if host, err := url.Parse(fresh.EndpointURL); err == nil && host.Host != "" && !netutil.IsLocalHost(host.Host) {
			mode = "hosted"
		}
		return api.LLMSettingsStatus{
			Enabled:             enabled,
			Active:              active,
			EndpointURL:         fresh.EndpointURL,
			Model:               fresh.Model,
			EgressAck:           fresh.EgressAck,
			HasAPIKey:           fresh.APIKey != "",
			SubscriptionStatus:  settings.SubscriptionStatus{Provider: selectedProvider, Connected: connected},
			Mode:                mode,
			ConfidenceThreshold: fresh.ConfidenceThreshold,
		}, nil
	}
	apiSrv.LLMTester = func(rctx context.Context, candidate api.LLMTestConfig) (api.LLMTestResult, error) {
		fresh, err := settings.ResolveLLMConfig(rctx, d, envLLM, decryptKey)
		if err != nil {
			return api.LLMTestResult{}, err
		}
		apiKey := candidate.APIKey
		if apiKey == "" && !candidate.ClearAPIKey {
			apiKey = fresh.APIKey
		}
		probe, err := llmclassifier.New(llmclassifier.Config{
			Subscriptions:        subscriptions,
			SubscriptionProvider: candidate.SubscriptionProvider,
			EndpointURL:          candidate.EndpointURL,
			Model:                candidate.Model,
			APIKey:               apiKey,
			EgressAck:            candidate.EgressAck,
			ConfidenceThreshold:  candidate.ConfidenceThreshold,
			Timeout:              cfg.LLMTimeout,
		}, log)
		if err != nil {
			return api.LLMTestResult{}, err
		}
		if probe == nil {
			return api.LLMTestResult{}, fmt.Errorf("classifier did not enable")
		}
		started := time.Now()
		result, err := probe.Classify(rctx, "Suchi connection test",
			"Connection test document. No user document content is included.", nil, nil,
			llmclassifier.ClassificationVocabulary{}, nil)
		if err != nil {
			return api.LLMTestResult{}, err
		}
		return api.LLMTestResult{
			Title: result.Title, Correspondent: result.Correspondent, Tags: result.Tags,
			JDCategory: result.JDCategory, Confidence: result.Confidence,
			Language: result.Language, ElapsedMS: time.Since(started).Milliseconds(),
		}, nil
	}
	// Keep token issuance behind the auth plugin boundary.
	apiSrv.TokenIssuer = la.IssueAPIToken
	apiSrv.LLMReloader = func(rctx context.Context) error {
		fresh, err := settings.ResolveLLMConfig(rctx, d, envLLM, decryptKey)
		if err != nil {
			return err
		}
		if fresh.Disabled || (fresh.EndpointURL == "" && fresh.SubscriptionProvider == "") || (fresh.SubscriptionProvider != "" && !subscriptionConnected(rctx, fresh.SubscriptionProvider)) {
			llm.Disable()
			return nil
		}
		if err := llm.SetConfig(llmclassifier.Config{
			Subscriptions:        subscriptions,
			SubscriptionProvider: fresh.SubscriptionProvider,
			EndpointURL:          fresh.EndpointURL,
			Model:                fresh.Model,
			APIKey:               fresh.APIKey,
			EgressAck:            fresh.EgressAck,
			ConfidenceThreshold:  fresh.ConfidenceThreshold,
			Timeout:              cfg.LLMTimeout,
		}); err != nil {
			return err
		}
		return nil
	}
	// Mail-account writes reload the supervisor in place.
	apiSrv.EmailwatchReload = sup.Reload
	apiSrv.EmailwatchAEAD = decryptKey
	apiSrv.EmailwatchMSAL = msalManager
	apiSrv.WithJobs(disp).Register(mux)
	demoRL, err := configureDemo(cfg, d, apiSrv, demoAnon, la.IssueDemoSession, log)
	if err != nil {
		log.Error("main.demo.refused", "reason", err.Error())
		return fmt.Errorf("main.demo.refused: %w", err)
	}
	apiSrv.AttachDecrypt(mux, api.DecryptDeps{Key: decryptKey, CAS: cas})
	if opts.Configure != nil {
		if err := opts.Configure(&Services{
			DB: d, Mux: mux, Jobs: disp, Approvals: apvEngine, Actions: actions, Log: log,
		}); err != nil {
			log.Error("main.configure", "err", err)
			return fmt.Errorf("main.configure: %w", err)
		}
	}

	oidcAuthorizationURL := ""
	if oa != nil {
		oidcAuthorizationURL = oa.AuthorizationEndpoint()
	}
	mainHandler := buildHTTPHandler(mux, cfg, authChain, oidcAuthorizationURL, demoRL, m, log)
	var shareHandler http.Handler
	if cfg.ShareListenAddr != "" {
		shareMux := http.NewServeMux()
		apiSrv.RegisterShareSurface(shareMux, api.ShareSurface{
			PublicOnly: true,
			Origin:     cfg.SharePublicURL,
		})
		shareMux.HandleFunc("/", http.NotFound)
		shareHandler = buildShareHTTPHandler(shareMux, cfg, m, log)
	}
	endpoints, err := bindHTTPEndpoints(ctx, cfg, tlsConfig, mainHandler, shareHandler)
	if err != nil {
		log.Error("main.listen.bind_failed", "err", err)
		return fmt.Errorf("main.listen.bind_failed: %w", err)
	}
	defer closeHTTPEndpoints(endpoints)

	// Both configured sockets are bound before runtime work starts. Neither
	// accepts HTTP traffic until every worker below has initialized.
	if _, err := disp.ReclaimOrphaned(ctx); err != nil {
		log.Warn("jobs.boot_reclaim_failed", "err", err.Error())
	}
	go disp.Run(ctx)
	defer func() { cancel(); disp.Stop() }()
	go trashService.Run(ctx)
	go backupScheduler.Run(ctx, d, log)
	freshFSWatch, _, err := resolveFSWatcher(ctx)
	if err == nil {
		err = fsSupervisor.Reload(ctx, freshFSWatch)
	}
	if err != nil {
		if errors.Is(err, fswatch.ErrOwnerNotFound) {
			log.Warn("main.fswatch.disabled", "reason", err.Error())
		} else {
			log.Error("main.fswatch.new", "err", err.Error())
			return fmt.Errorf("main.fswatch.new: %w", err)
		}
	}
	defer fsSupervisor.Stop()
	go sup.Run(ctx)
	if cfg.DemoMode {
		go demo.Loop(ctx, demo.TickerOptions{
			DB: d, Log: log,
			TTL: time.Duration(cfg.DemoScratchTTLMinutes) * time.Minute,
		})
	}

	audit.Log(ctx, d, log, audit.Event{
		Action:     "server.start",
		ObjectKind: "server",
	})

	return runHTTPEndpoints(ctx, cancel, endpoints, log)
}

// logEgressSurface records the effective outbound integrations gathered by
// enumerateEgress. Values are already redacted for safe operational logs.
func logEgressSurface(log *slog.Logger, egress []string) {
	if len(egress) == 0 {
		log.Info("main.egress.surface", "outbound", "none",
			"detail", "stock install; no configured outbound connections")
	} else {
		log.Info("main.egress.surface", "outbound", egress)
	}
}

func resolveLLMEgressEndpoint(cfg settings.LLMConfig, enabled bool, subscriptions *llmclassifier.Subscriptions) string {
	if !enabled {
		return ""
	}
	if cfg.SubscriptionProvider != "" {
		return subscriptions.Endpoint(cfg.SubscriptionProvider)
	}
	return cfg.EndpointURL
}
