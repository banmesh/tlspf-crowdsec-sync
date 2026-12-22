package main

import (
	"archive/tar"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/joho/godotenv"
)

type Config struct {
	Repository  string
	Branch      string
	WorkDir     string
	SyncDir     string
	Interval    time.Duration
	SyncOnStart bool

	CrowdSecDir  string
	CrowdSecMode string
	CrowdSecName string
	BackupDir    string
	ApplyOnSync  bool
	ProtectGlobs []string

	DoBackup  bool
	DoRestart bool

	NotifierType        string
	GotifyURL           string
	GotifyToken         string
	GotifyPriority      int
	NtfyUrl             string
	NtfyTopic           string
	NtfyAuthToken       string
	NtfyPriority        int
	NotifyOnNewScenario bool
	NotifyOnSyncError   bool
}

func loadConfig() Config {
	_ = godotenv.Load()

	return Config{
		Repository:  getEnv("GIT_REPOSITORY", "https://github.com/banmesh/crowdsec-tlsfp-configs.git"),
		Branch:      getEnv("GIT_BRANCH", "main"),
		WorkDir:     getEnv("GIT_WORKDIR", "/data/repository"),
		SyncDir:     getEnv("SYNC_DIRECTORY", "/data/synced"),
		Interval:    getDuration("SYNC_INTERVAL", 5*time.Minute),
		SyncOnStart: getBool("SYNC_ON_START", true),

		CrowdSecDir:  getEnv("CROWDSEC_DIR", "/etc/crowdsec"),
		CrowdSecMode: getEnv("CROWDSEC_MODE", "systemd"),
		CrowdSecName: getEnv("CROWDSEC_CONTAINER", "crowdsec"),
		BackupDir:    getEnv("CROWDSEC_BACKUP_DIR", "/data/crowdsec-backup"),
		ApplyOnSync:  getBool("CROWDSEC_APPLY", false),
		ProtectGlobs: loadProtectList(getEnv("CROWDSEC_PROTECT_FILE", "")),
		DoBackup:     getBool("CROWDSEC_BACKUP", true),
		DoRestart:    getBool("CROWDSEC_RESTART", true),

		NotifyOnNewScenario: getBool("NOTIFY_ON_NEW_SCENARIO", false),
		NotifyOnSyncError:   getBool("NOTIFY_ON_SYNC_ERROR", false),
		NotifierType:        getEnv("NOTIFIER_TYPE", "gotify"), // gotify or ntfy
		GotifyURL:           getEnv("GOTIFY_URL", ""),
		GotifyToken:         getEnv("GOTIFY_TOKEN", ""),
		GotifyPriority:      getInt("GOTIFY_PRIORITY", 5),
		NtfyUrl:             getEnv("NTFY_URL", "https://ntfy.sh"),
		NtfyTopic:           getEnv("NTFY_TOPIC", ""),
		NtfyAuthToken:       getEnv("NTFY_AUTH_TOKEN", ""),
		NtfyPriority:        getInt("NTFY_PRIORITY", 5),
	}
}

func getEnv(key, fallback string) string {
	if value := os.Getenv(key); value != "" {
		return value
	}
	return fallback
}

func getInt(key string, def int) int {
	v := os.Getenv(key)
	if v == "" {
		return def
	}
	n, err := strconv.Atoi(v)
	if err != nil {
		log.Fatalf("Invalid %s: %v", key, err)
	}
	return n
}

func getBool(key string, fallback bool) bool {
	value := os.Getenv(key)
	if value == "" {
		return fallback
	}
	b, err := strconv.ParseBool(value)
	if err != nil {
		log.Fatalf("Invalid %s: %v", key, err)
	}
	return b
}

func getDuration(key string, fallback time.Duration) time.Duration {
	value := os.Getenv(key)
	if value == "" {
		return fallback
	}
	duration, err := time.ParseDuration(value)
	if err != nil {
		log.Fatalf("Invalid %s: %v", key, err)
	}
	if duration <= 0 {
		log.Fatalf("%s must be greater than zero", key)
	}
	return duration
}

func loadProtectList(path string) []string {
	if path == "" {
		return nil
	}
	data, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			log.Printf("protect list %s not found, nothing protected", path)
			return nil
		}
		log.Fatalf("reading protect list %s: %v", path, err)
	}
	var out []string
	for _, line := range strings.Split(string(data), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		out = append(out, line)
	}
	return out
}

func isProtected(rel string, globs []string) bool {
	rel = filepath.ToSlash(rel)
	for _, g := range globs {
		g = strings.TrimSpace(g)
		if g == "" {
			continue
		}
		// "dir/*" means "everything under dir/"
		if strings.HasSuffix(g, "/*") {
			prefix := strings.TrimSuffix(g, "/*") + "/"
			if strings.HasPrefix(rel, prefix) {
				return true
			}
			continue
		}
		if ok, _ := filepath.Match(g, rel); ok {
			return true
		}
	}
	return false
}

func git(ctx context.Context, dir string, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, "git", args...)
	cmd.Dir = dir
	output, err := cmd.CombinedOutput()
	if err != nil {
		return "", fmt.Errorf(
			"git %s failed: %w: %s",
			strings.Join(args, " "),
			err,
			strings.TrimSpace(string(output)),
		)
	}
	return strings.TrimSpace(string(output)), nil
}

func isGitRepository(dir string) bool {
	_, err := os.Stat(filepath.Join(dir, ".git"))
	return err == nil
}

func cloneRepository(ctx context.Context, cfg Config) error {
	if err := os.MkdirAll(filepath.Dir(cfg.WorkDir), 0755); err != nil {
		return err
	}
	log.Printf("Cloning repository: %s", cfg.Repository)
	_, err := git(ctx, "",
		"clone", "--single-branch", "--branch", cfg.Branch,
		cfg.Repository, cfg.WorkDir,
	)
	return err
}

func shortSHA(s string) string {
	if len(s) > 12 {
		return s[:12]
	}
	return s
}

func updateRepository(ctx context.Context, cfg Config) error {
	if !isGitRepository(cfg.WorkDir) {
		return cloneRepository(ctx, cfg)
	}

	log.Println("Checking GitHub for updates...")

	before, err := git(ctx, cfg.WorkDir, "rev-parse", "HEAD")
	if err != nil {
		return err
	}

	if _, err := git(ctx, cfg.WorkDir, "fetch", "--prune", "origin", cfg.Branch); err != nil {
		return err
	}

	if _, err := git(ctx, cfg.WorkDir, "reset", "--hard", "origin/"+cfg.Branch); err != nil {
		return err
	}

	after, err := git(ctx, cfg.WorkDir, "rev-parse", "HEAD")
	if err != nil {
		return err
	}

	if before == after {
		log.Println("Repository is already up to date")
	} else {
		log.Printf("Repository updated: %s -> %s", shortSHA(before), shortSHA(after))
	}
	return nil
}

// extractArchive streams `git archive HEAD` into destination.
func extractArchive(ctx context.Context, cfg Config, destination string) error {
	cmd := exec.CommandContext(ctx, "git", "archive", "--format=tar", "HEAD")
	cmd.Dir = cfg.WorkDir

	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	if err := cmd.Start(); err != nil {
		return err
	}

	cleaned := false
	cleanup := func() {
		if cleaned {
			return
		}
		cleaned = true
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
	}

	reader := tar.NewReader(stdout)

	for {
		header, err := reader.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			cleanup()
			return err
		}

		// Skip metadata-only entries that git archive can emit for long paths.
		switch header.Typeflag {
		case tar.TypeXHeader, tar.TypeXGlobalHeader,
			tar.TypeGNULongName, tar.TypeGNULongLink:
			continue
		}

		name := filepath.Clean(filepath.FromSlash(header.Name))
		if name == "." ||
			filepath.IsAbs(name) ||
			name == ".." ||
			strings.HasPrefix(name, ".."+string(os.PathSeparator)) {
			cleanup()
			return fmt.Errorf("unsafe archive path: %s", header.Name)
		}

		target := filepath.Join(destination, name)
		destPrefix := destination + string(os.PathSeparator)
		if !strings.HasPrefix(target, destPrefix) {
			cleanup()
			return fmt.Errorf("archive path outside destination: %s", name)
		}

		switch header.Typeflag {
		case tar.TypeDir:
			if err := os.MkdirAll(target, os.FileMode(header.Mode)&0755); err != nil {
				cleanup()
				return err
			}

		case tar.TypeReg:
			if err := os.MkdirAll(filepath.Dir(target), 0755); err != nil {
				cleanup()
				return err
			}
			file, err := os.OpenFile(
				target,
				os.O_CREATE|os.O_TRUNC|os.O_WRONLY,
				os.FileMode(header.Mode)&0644,
			)
			if err != nil {
				cleanup()
				return err
			}
			_, copyErr := io.Copy(file, reader)
			closeErr := file.Close()
			if copyErr != nil {
				cleanup()
				return copyErr
			}
			if closeErr != nil {
				cleanup()
				return closeErr
			}

		case tar.TypeSymlink:
			if err := os.MkdirAll(filepath.Dir(target), 0755); err != nil {
				cleanup()
				return err
			}

			rawLink := filepath.FromSlash(header.Linkname)
			if filepath.IsAbs(rawLink) {
				cleanup()
				return fmt.Errorf("unsafe absolute symlink: %s", header.Name)
			}

			link := filepath.Clean(filepath.Join(filepath.Dir(name), rawLink))
			if link == ".." || strings.HasPrefix(link, ".."+string(os.PathSeparator)) {
				cleanup()
				return fmt.Errorf("unsafe symlink: %s -> %s", header.Name, header.Linkname)
			}

			_ = os.Remove(target)
			if err := os.Symlink(rawLink, target); err != nil {
				cleanup()
				return err
			}

		default:
			cleanup()
			return fmt.Errorf("unsupported archive entry: %s (type %v)", header.Name, header.Typeflag)
		}
	}

	_, _ = io.Copy(io.Discard, stdout)
	cleaned = true
	return cmd.Wait()
}

func syncFiles(ctx context.Context, cfg Config) error {
	parent := filepath.Dir(cfg.SyncDir)
	if err := os.MkdirAll(parent, 0755); err != nil {
		return err
	}

	tempDir, err := os.MkdirTemp(parent, ".sync-")
	if err != nil {
		return err
	}
	defer func() {
		if err := os.RemoveAll(tempDir); err != nil {
			log.Printf("warning: could not remove temp dir %s: %v", tempDir, err)
		}
	}()

	log.Println("Exporting repository contents...")
	if err := extractArchive(ctx, cfg, tempDir); err != nil {
		return err
	}

	if _, err := os.Stat(tempDir); err != nil {
		return fmt.Errorf("temp sync directory missing after export: %w", err)
	}

	backupDir := cfg.SyncDir + ".old"

	if err := os.RemoveAll(backupDir); err != nil {
		return fmt.Errorf("removing stale backup %s: %w", backupDir, err)
	}

	exists := false
	if _, err := os.Stat(cfg.SyncDir); err == nil {
		exists = true
		if err := os.Rename(cfg.SyncDir, backupDir); err != nil {
			return fmt.Errorf("moving current sync dir to backup: %w", err)
		}
	} else if !os.IsNotExist(err) {
		return err
	}

	if err := os.Rename(tempDir, cfg.SyncDir); err != nil {
		if exists {
			if rbErr := os.Rename(backupDir, cfg.SyncDir); rbErr != nil {
				log.Printf("rollback failed: %v (backup still at %s)", rbErr, backupDir)
			}
		}
		return fmt.Errorf("activating new sync dir: %w", err)
	}

	if err := os.RemoveAll(backupDir); err != nil {
		log.Printf("warning: could not remove backup %s: %v", backupDir, err)
	}

	log.Println("Repository synchronised successfully")
	return nil
}

// ---------- CrowdSec apply stage ----------

func copyFile(src, dst string, mode os.FileMode) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer func() {
		if err := in.Close(); err != nil {
			log.Printf("warning: closing %s: %v", src, err)
		}
	}()

	out, err := os.OpenFile(dst, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, mode&0644)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		if closeErr := out.Close(); closeErr != nil {
			log.Printf("warning: closing %s: %v", dst, closeErr)
		}
		return err
	}
	return out.Close()
}

type applyResult struct {
	added   []string
	updated []string
}

// applyNewFiles copies YAML files from src to dst. Files that don't exist yet
// are added; files that exist with different content are updated; files with
// identical content and files matching a protect glob are skipped.
// Returns the added and updated file lists.
func applyNewFiles(cfg Config, src, dst string) (applyResult, error) {
	var res applyResult

	err := filepath.Walk(src, func(path string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(src, path)
		if err != nil {
			return err
		}
		if rel == "." {
			return nil
		}

		relSlash := filepath.ToSlash(rel)

		if info.IsDir() {
			return nil
		}

		ext := strings.ToLower(filepath.Ext(rel))
		if ext != ".yaml" && ext != ".yml" {
			log.Printf("not a yaml file, skipping: %s", relSlash)
			return nil
		}

		if isProtected(relSlash, cfg.ProtectGlobs) {
			log.Printf("protected, skipping: %s", relSlash)
			return nil
		}

		if info.Mode()&os.ModeSymlink != 0 {
			log.Printf("skipping symlink in apply stage: %s", relSlash)
			return nil
		}

		target := filepath.Join(dst, rel)
		existed := false

		if _, err := os.Stat(target); err == nil {
			existed = true
			equal, err := filesEqual(path, target)
			if err != nil {
				return err
			}
			if equal {
				return nil
			}
			log.Printf("changed, updating: %s", relSlash)
		} else if !os.IsNotExist(err) {
			return err
		}

		if err := os.MkdirAll(filepath.Dir(target), 0755); err != nil {
			return err
		}
		if err := copyFile(path, target, info.Mode()); err != nil {
			return err
		}

		if existed {
			res.updated = append(res.updated, relSlash)
		} else {
			res.added = append(res.added, relSlash)
		}
		return nil
	})

	return res, err
}
func filesEqual(a, b string) (bool, error) {
	fa, err := os.Stat(a)
	if err != nil {
		return false, err
	}
	fb, err := os.Stat(b)
	if err != nil {
		return false, err
	}
	if fa.Size() != fb.Size() {
		return false, nil
	}

	ba, err := os.ReadFile(a)
	if err != nil {
		return false, err
	}
	bb, err := os.ReadFile(b)
	if err != nil {
		return false, err
	}
	return bytes.Equal(ba, bb), nil
}

func validateCrowdSec(ctx context.Context, cfg Config) error {
	var cmd *exec.Cmd
	switch cfg.CrowdSecMode {
	case "docker":
		cmd = exec.CommandContext(ctx, "docker", "exec", cfg.CrowdSecName, "crowdsec", "-t")
	default:
		cmd = exec.CommandContext(ctx, "crowdsec", "-t")
	}
	out, err := cmd.CombinedOutput()
	if err != nil {
		return fmt.Errorf("crowdsec -t failed: %w: %s", err, strings.TrimSpace(string(out)))
	}
	return nil
}

func backupDir(src, dst string) error {
	_ = os.RemoveAll(dst)
	out, err := exec.Command("cp", "-a", src, dst).CombinedOutput()
	if err != nil {
		return fmt.Errorf("cp -a %s %s: %w: %s", src, dst, err, strings.TrimSpace(string(out)))
	}
	return nil
}

func restoreDir(backup, live string) error {
	if err := os.RemoveAll(live); err != nil {
		return err
	}
	out, err := exec.Command("cp", "-a", backup, live).CombinedOutput()
	if err != nil {
		return fmt.Errorf("cp -a %s %s: %w: %s", backup, live, err, strings.TrimSpace(string(out)))
	}
	return nil
}

func reloadCrowdSec(ctx context.Context, cfg Config) error {
	var cmd *exec.Cmd
	switch cfg.CrowdSecMode {
	case "docker":
		cmd = exec.CommandContext(ctx, "docker", "exec", cfg.CrowdSecName, "cscli", "reload")
	default:
		cmd = exec.CommandContext(ctx, "systemctl", "reload", "crowdsec")
	}
	out, err := cmd.CombinedOutput()
	if err != nil {
		return fmt.Errorf("reload failed: %w: %s", err, strings.TrimSpace(string(out)))
	}
	return nil
}

func restartCrowdSec(ctx context.Context, cfg Config) error {
	var cmd *exec.Cmd
	switch cfg.CrowdSecMode {
	case "docker":
		cmd = exec.CommandContext(ctx, "docker", "restart", cfg.CrowdSecName)
	default:
		cmd = exec.CommandContext(ctx, "systemctl", "restart", "crowdsec")
	}
	return cmd.Run()
}

func applyToCrowdSec(ctx context.Context, cfg Config) error {
	if !cfg.ApplyOnSync {
		return nil
	}

	log.Println("Applying new files to CrowdSec...")

	// The GitHub repo has a top-level `crowdsec/` directory; /etc/crowdsec is
	// already the CrowdSec root, so strip that prefix.
	src := cfg.SyncDir
	if _, err := os.Stat(filepath.Join(cfg.SyncDir, "crowdsec")); err == nil {
		src = filepath.Join(cfg.SyncDir, "crowdsec")
	}
	log.Printf("Using source root: %s", src)

	// 1. Pre-apply validation (skippable for dummy tests)
	if cfg.CrowdSecMode != "none" {
		if err := validateCrowdSec(ctx, cfg); err != nil {
			return fmt.Errorf("pre-apply validation failed (live untouched): %w", err)
		}
	} else {
		log.Println("CrowdSec mode=none, skipping pre-apply validation")
	}

	// 2. Backup (optional)
	if cfg.DoBackup {
		if err := backupDir(cfg.CrowdSecDir, cfg.BackupDir); err != nil {
			return fmt.Errorf("backup failed: %w", err)
		}
		log.Printf("Backed up %s -> %s", cfg.CrowdSecDir, cfg.BackupDir)
	} else {
		log.Println("CROWDSEC_BACKUP=false, skipping backup")
	}

	// 3. Apply new and changed files (protected paths untouched)
	result, err := applyNewFiles(cfg, src, cfg.CrowdSecDir)
	if err != nil {
		log.Printf("apply failed: %v", err)
		if cfg.DoBackup {
			log.Println("Restoring from backup...")
			if rbErr := restoreDir(cfg.BackupDir, cfg.CrowdSecDir); rbErr != nil {
				log.Printf("ROLLBACK FAILED: %v (backup at %s)", rbErr, cfg.BackupDir)
			}
		}
		if cfg.DoRestart && cfg.CrowdSecMode != "none" {
			_ = restartCrowdSec(ctx, cfg)
		}
		return err
	}

	if len(result.added) == 0 && len(result.updated) == 0 {
		log.Println("No files to apply")
		return nil
	}

	log.Printf("Applied %d new file(s), %d updated file(s)",
		len(result.added), len(result.updated))
	if len(result.added) > 0 {
		log.Printf("  added: %v", result.added)
	}
	if len(result.updated) > 0 {
		log.Printf("  updated: %v", result.updated)
	}

	// 4. Post-apply validation (skippable for dummy tests)
	if cfg.CrowdSecMode != "none" {
		if err := validateCrowdSec(ctx, cfg); err != nil {
			log.Printf("post-apply validation failed, rolling back: %v", err)
			if cfg.DoBackup {
				if rbErr := restoreDir(cfg.BackupDir, cfg.CrowdSecDir); rbErr != nil {
					log.Printf("ROLLBACK FAILED: %v (backup at %s)", rbErr, cfg.BackupDir)
				}
			}
			if cfg.DoRestart {
				_ = restartCrowdSec(ctx, cfg)
			}
			return fmt.Errorf("post-apply validation failed: %w", err)
		}
	} else {
		log.Println("CrowdSec mode=none, skipping post-apply validation")
	}

	// 5. Reload (optional)
	if !cfg.DoRestart {
		log.Println("CROWDSEC_RESTART=false, skipping reload")
		if cfg.NotifyOnNewScenario {
			notifyScenarios(cfg, result)
		}
		return nil
	}

	if cfg.CrowdSecMode == "none" {
		log.Println("CrowdSec mode=none, skipping reload")
		if cfg.NotifyOnNewScenario {
			notifyScenarios(cfg, result)
		}
		return nil
	}

	if err := reloadCrowdSec(ctx, cfg); err != nil {
		log.Printf("reload failed, rolling back: %v", err)
		if cfg.DoBackup {
			if rbErr := restoreDir(cfg.BackupDir, cfg.CrowdSecDir); rbErr != nil {
				log.Printf("ROLLBACK FAILED: %v (backup at %s)", rbErr, cfg.BackupDir)
			}
		}
		_ = restartCrowdSec(ctx, cfg)
		return fmt.Errorf("reload failed, rolled back: %w", err)
	}

	log.Println("CrowdSec reloaded with new configuration")

	if cfg.NotifyOnNewScenario {
		notifyScenarios(cfg, result)
	}
	return nil
}

func synchronise(ctx context.Context, cfg Config) error {
	log.Println("----------------------------------------")
	log.Println("Starting synchronisation")

	if err := updateRepository(ctx, cfg); err != nil {
		return fmt.Errorf("repository update: %w", err)
	}
	if err := syncFiles(ctx, cfg); err != nil {
		return fmt.Errorf("file synchronisation: %w", err)
	}
	if err := applyToCrowdSec(ctx, cfg); err != nil {
		return fmt.Errorf("crowdsec apply: %w", err)
	}

	log.Println("Synchronisation completed")
	return nil
}

// Send Notifications

// shared HTTP client (connection reuse + single timeout)
var httpClient = &http.Client{
	Timeout: 10 * time.Second,
	Transport: &http.Transport{
		Proxy:               http.ProxyFromEnvironment,
		DialContext:         (&net.Dialer{Timeout: 10 * time.Second, KeepAlive: 30 * time.Second}).DialContext,
		MaxIdleConns:        100,
		IdleConnTimeout:     90 * time.Second,
		TLSHandshakeTimeout: 10 * time.Second,
		ForceAttemptHTTP2:   true,
	},
}

// --- Notifiers ---
func sendGotify(subject, body string, cfg Config) {
	payload := map[string]interface{}{
		"title":    subject,
		"message":  body,
		"priority": cfg.GotifyPriority,
	}
	jsonData, err := json.Marshal(payload)
	if err != nil {
		log.Println("[Gotify] Marshal error:", err)
		return
	}
	base := strings.TrimRight(cfg.GotifyURL, "/")
	url := fmt.Sprintf("%s/message?token=%s", base, cfg.GotifyToken)
	req, err := http.NewRequest("POST", url, bytes.NewBuffer(jsonData))
	if err != nil {
		log.Println("[Gotify] Request creation error:", err)
		return
	}
	req.Header.Set("Content-Type", "application/json")

	resp, err := httpClient.Do(req)
	if err != nil {
		log.Println("[Gotify] Send error:", err)
		return
	}
	defer func() {
		_, _ = io.Copy(io.Discard, resp.Body)
		if err := resp.Body.Close(); err != nil {
			log.Printf("[gotify] warning: closing response body: %v", err)
		}
	}()

	if resp.StatusCode >= 200 && resp.StatusCode < 300 {
		log.Println("[Gotify] Notification sent")
	} else {
		log.Println("[Gotify] Server returned:", resp.Status)
	}
}

func sendNtfy(subject, body string, cfg Config) {
	base := strings.TrimRight(cfg.NtfyUrl, "/")
	url := fmt.Sprintf("%s/%s", base, cfg.NtfyTopic)

	req, err := http.NewRequest("POST", url, strings.NewReader(body))
	if err != nil {
		log.Println("[ntfy] Request creation error:", err)
		return
	}

	req.Header.Set("Content-Type", "text/plain")
	req.Header.Set("Title", subject)
	req.Header.Set("Priority", strconv.Itoa(cfg.NtfyPriority))
	if cfg.NtfyAuthToken != "" {
		req.Header.Set("Authorization", "Bearer "+cfg.NtfyAuthToken)
	}

	resp, err := httpClient.Do(req)
	if err != nil {
		log.Println("[ntfy] Send error:", err)
		return
	}

	defer func() {
		_, _ = io.Copy(io.Discard, resp.Body)
		if err := resp.Body.Close(); err != nil {
			log.Printf("[ntfy] warning: closing response body: %v", err)
		}
	}()

	if resp.StatusCode >= 200 && resp.StatusCode < 300 {
		log.Println("[ntfy] Notification sent")
	} else {
		log.Println("[ntfy] Server returned:", resp.Status)
	}
}

func sendNotification(cfg Config, subject, body string) {
	switch cfg.NotifierType {
	case "ntfy":
		if cfg.NtfyUrl == "" || cfg.NtfyTopic == "" {
			log.Println("[ntfy] misconfigured: NTFY_URL or NTFY_TOPIC is empty, skipping notification")
			return
		}
		sendNtfy(subject, body, cfg)
	default:
		if cfg.GotifyURL == "" || cfg.GotifyToken == "" {
			log.Println("[gotify] misconfigured: GOTIFY_URL or GOTIFY_TOKEN is empty, skipping notification")
			return
		}
		sendGotify(subject, body, cfg)
	}
}

// Notifier Helper

func isScenario(rel string) bool {
	rel = filepath.ToSlash(rel)
	rel = strings.TrimPrefix(rel, "crowdsec/")
	return strings.HasPrefix(rel, "scenarios/")
}

func notifyScenarios(cfg Config, result applyResult) {
	var addedScenarios, updatedScenarios []string
	for _, f := range result.added {
		if isScenario(f) {
			addedScenarios = append(addedScenarios, f)
		}
	}
	for _, f := range result.updated {
		if isScenario(f) {
			updatedScenarios = append(updatedScenarios, f)
		}
	}
	if len(addedScenarios) == 0 && len(updatedScenarios) == 0 {
		return
	}

	var subject string
	switch {
	case len(addedScenarios) > 0 && len(updatedScenarios) > 0:
		subject = fmt.Sprintf("CrowdSec: %d new, %d updated scenario(s) synced",
			len(addedScenarios), len(updatedScenarios))
	case len(addedScenarios) > 0:
		subject = fmt.Sprintf("%d new CrowdSec scenario(s) synced", len(addedScenarios))
	default:
		subject = fmt.Sprintf("%d CrowdSec scenario(s) updated", len(updatedScenarios))
	}

	var b strings.Builder
	b.WriteString("Applied to CrowdSec:\n\n")
	if len(addedScenarios) > 0 {
		b.WriteString("New:\n")
		for _, s := range addedScenarios {
			b.WriteString("- ")
			b.WriteString(s)
			b.WriteString("\n")
		}
	}
	if len(updatedScenarios) > 0 {
		if len(addedScenarios) > 0 {
			b.WriteString("\n")
		}
		b.WriteString("Updated:\n")
		for _, s := range updatedScenarios {
			b.WriteString("- ")
			b.WriteString(s)
			b.WriteString("\n")
		}
	}

	sendNotification(cfg, subject, b.String())
}

// Validate notifier configuration
func validateNotifierConfig(cfg Config) error {
	// Always validate the type — even if notifications are currently off,
	// so a typo surfaces now rather than when you flip the switch later.
	switch cfg.NotifierType {
	case "gotify", "ntfy":
		// ok
	default:
		return fmt.Errorf("unknown NOTIFIER_TYPE %q (expected gotify or ntfy)", cfg.NotifierType)
	}

	if !cfg.NotifyOnNewScenario && !cfg.NotifyOnSyncError {
		return nil
	}

	switch cfg.NotifierType {
	case "gotify":
		if cfg.GotifyURL == "" {
			return fmt.Errorf("NOTIFIER_TYPE=gotify requires GOTIFY_URL")
		}
		if cfg.GotifyToken == "" {
			return fmt.Errorf("NOTIFIER_TYPE=gotify requires GOTIFY_TOKEN")
		}
	case "ntfy":
		if cfg.NtfyUrl == "" {
			return fmt.Errorf("NOTIFIER_TYPE=ntfy requires NTFY_URL")
		}
		if cfg.NtfyTopic == "" {
			return fmt.Errorf("NOTIFIER_TYPE=ntfy requires NTFY_TOPIC")
		}
	}

	return nil
}

func main() {
	cfg := loadConfig()

	if err := validateNotifierConfig(cfg); err != nil {
		log.Fatalf("Notifier configuration invalid: %v", err)
	}

	log.Println("CrowdSec TLSFP configuration synchroniser")
	log.Printf("Repository: %s", cfg.Repository)
	log.Printf("Branch: %s", cfg.Branch)
	log.Printf("Destination: %s", cfg.SyncDir)
	log.Printf("Interval: %s", cfg.Interval)
	log.Printf("CrowdSec apply: %v (mode=%s dir=%s)", cfg.ApplyOnSync, cfg.CrowdSecMode, cfg.CrowdSecDir)
	if len(cfg.ProtectGlobs) > 0 {
		log.Printf("Protected patterns: %v", cfg.ProtectGlobs)
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	if cfg.SyncOnStart {
		if err := synchronise(ctx, cfg); err != nil && ctx.Err() == nil {
			log.Printf("Initial synchronisation failed: %v", err)
			if cfg.NotifyOnSyncError {
				sendNotification(cfg,
					"CrowdSec sync failed (initial)",
					err.Error())
			}
		}
	}

	ticker := time.NewTicker(cfg.Interval)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			log.Println("Shutting down")
			return
		case <-ticker.C:
			if err := synchronise(ctx, cfg); err != nil && ctx.Err() == nil {
				log.Printf("Synchronisation failed: %v", err)
				if cfg.NotifyOnSyncError {
					sendNotification(cfg,
						"CrowdSec sync failed",
						err.Error())
				}
			}
		}
	}
}
