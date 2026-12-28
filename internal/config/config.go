package config

import (
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"tgbot/internal/credentials"
	"tgbot/internal/provider"
)

type Config struct {
	DataDir   string          `json:"dataDir"`
	WebApp    WebAppConfig    `json:"webApp,omitzero"`
	LoopGuard LoopGuardConfig `json:"loopGuard,omitzero"`
	UsageCaps UsageCapsConfig `json:"usageCaps,omitzero"`
	Bots      []BotConfig     `json:"bots"`
}

// LoopGuardConfig configures consecutive identical tool-failure protection.
// Defaults (when zero): enabled, steer at 5, stop interactive off (0), stop unattended at 20.
type LoopGuardConfig struct {
	Disabled         bool `json:"disabled,omitempty"`
	SteerAt          int  `json:"steerAt,omitempty"`
	StopAt           int  `json:"stopAt,omitempty"`
	UnattendedStopAt int  `json:"unattendedStopAt,omitempty"`
}

func (l LoopGuardConfig) Effective(override LoopGuardConfig) LoopGuardConfig {
	out := LoopGuardConfig{
		Disabled:         l.Disabled,
		SteerAt:          l.SteerAt,
		StopAt:           l.StopAt,
		UnattendedStopAt: l.UnattendedStopAt,
	}
	if override.Disabled {
		out.Disabled = true
	}
	if override.SteerAt > 0 {
		out.SteerAt = override.SteerAt
	}
	if override.StopAt > 0 {
		out.StopAt = override.StopAt
	}
	if override.UnattendedStopAt > 0 {
		out.UnattendedStopAt = override.UnattendedStopAt
	}
	if out.SteerAt <= 0 {
		out.SteerAt = 5
	}
	if out.UnattendedStopAt <= 0 {
		out.UnattendedStopAt = 20
	}
	return out
}

func (l LoopGuardConfig) Validate() error {
	if l.SteerAt < 0 || l.StopAt < 0 || l.UnattendedStopAt < 0 {
		return errors.New("loopGuard thresholds must not be negative")
	}
	return nil
}

// UsageCapsConfig defines optional daily/monthly spend and token caps.
// Stops is "unattended" (default) or "all".
type UsageCapsConfig struct {
	DailyUSD      float64 `json:"dailyUsd,omitempty"`
	MonthlyUSD    float64 `json:"monthlyUsd,omitempty"`
	DailyTokens   int64   `json:"dailyTokens,omitempty"`
	MonthlyTokens int64   `json:"monthlyTokens,omitempty"`
	Stops         string  `json:"stops,omitempty"`
}

func (u UsageCapsConfig) Enabled() bool {
	return u.DailyUSD > 0 || u.MonthlyUSD > 0 || u.DailyTokens > 0 || u.MonthlyTokens > 0
}

func (u UsageCapsConfig) Validate() error {
	if u.DailyUSD < 0 || u.MonthlyUSD < 0 || u.DailyTokens < 0 || u.MonthlyTokens < 0 {
		return errors.New("usageCaps limits must not be negative")
	}
	switch strings.ToLower(strings.TrimSpace(u.Stops)) {
	case "", "unattended", "all":
		return nil
	default:
		return fmt.Errorf("usageCaps.stops must be 'unattended' or 'all' (got %q)", u.Stops)
	}
}

func (u UsageCapsConfig) Effective(override UsageCapsConfig) UsageCapsConfig {
	out := u
	if override.DailyUSD > 0 {
		out.DailyUSD = override.DailyUSD
	}
	if override.MonthlyUSD > 0 {
		out.MonthlyUSD = override.MonthlyUSD
	}
	if override.DailyTokens > 0 {
		out.DailyTokens = override.DailyTokens
	}
	if override.MonthlyTokens > 0 {
		out.MonthlyTokens = override.MonthlyTokens
	}
	if s := strings.ToLower(strings.TrimSpace(override.Stops)); s != "" {
		out.Stops = s
	} else {
		out.Stops = strings.ToLower(strings.TrimSpace(out.Stops))
	}
	if out.Stops == "" {
		out.Stops = "unattended"
	}
	return out
}

type WebAppConfig struct {
	Enabled    *bool  `json:"enabled,omitempty"`
	Listen     string `json:"listen,omitempty"`
	PublicURL  string `json:"publicUrl,omitempty"`
	MenuButton bool   `json:"menuButton,omitempty"`
}

func (w WebAppConfig) ServerEnabled() bool {
	if listen := strings.TrimSpace(w.Listen); strings.EqualFold(listen, "off") || strings.EqualFold(listen, "none") {
		return false
	}
	if w.Enabled != nil && !*w.Enabled {
		return false
	}
	return true
}

func (w WebAppConfig) HasPublicURL() bool {
	return w.ServerEnabled() && strings.TrimSpace(w.PublicURL) != ""
}

func (w WebAppConfig) ListenAddr() string {
	if addr := strings.TrimSpace(w.Listen); addr != "" {
		return addr
	}
	return "127.0.0.1:8765"
}

func (w WebAppConfig) Validate() error {
	if !w.ServerEnabled() {
		return nil
	}
	if _, _, err := net.SplitHostPort(w.ListenAddr()); err != nil {
		return fmt.Errorf("webApp.listen must be host:port: %w", err)
	}
	if raw := strings.TrimRight(strings.TrimSpace(w.PublicURL), "/"); raw != "" {
		parsed, err := url.Parse(raw)
		if err != nil || parsed.Scheme != "https" || parsed.Host == "" || parsed.RawQuery != "" || parsed.Fragment != "" {
			return errors.New("webApp.publicUrl must be an https:// URL with a host and no query or fragment")
		}
	}
	return nil
}

func (w WebAppConfig) BotURL(botID string) string {
	if !w.HasPublicURL() {
		return ""
	}
	base := strings.TrimRight(strings.TrimSpace(w.PublicURL), "/")
	return base + "/?bot=" + url.QueryEscape(botID)
}

type BotConfig struct {
	ID           string `json:"id"`
	Name         string `json:"name"`
	Soul         string `json:"soul"`
	Manager      bool   `json:"manager,omitempty"`
	TelegramID   int64  `json:"telegramId,omitempty"`
	managedToken string
	OwnerID      int64  `json:"ownerUserId"`
	Provider     string `json:"provider"`
	Model        string `json:"model"`
	Workspace    string `json:"workspace"`
	TurnTimeout  string          `json:"turnTimeout,omitempty"`
	Timezone     string          `json:"timezone,omitempty"`
	AutoMemory   bool            `json:"autoMemory,omitempty"`
	LoopGuard    LoopGuardConfig `json:"loopGuard,omitzero"`
	UsageCaps    UsageCapsConfig `json:"usageCaps,omitzero"`
}

var botIDPattern = regexp.MustCompile("^[a-zA-Z0-9_-]{1,64}$")

func Init(path string) error {
	if _, err := os.Stat(path); err == nil {
		return nil
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	root, err := filepath.Abs("data")
	if err != nil {
		return err
	}
	if profile := os.Getenv("TGBOT_PROFILE_DIR"); profile != "" {
		root = filepath.Join(profile, "data")
	}
	f, err := os.CreateTemp(dir, ".bots-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	err = json.NewEncoder(f).Encode(Config{DataDir: root, Bots: []BotConfig{}})
	closeErr := f.Close()
	if err != nil {
		return err
	}
	if closeErr != nil {
		return closeErr
	}
	if err := os.Link(f.Name(), path); !errors.Is(err, os.ErrExist) {
		return err
	}
	return nil
}

func Load(path string) (Config, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return Config{}, fmt.Errorf("read config: %w", err)
	}
	var cfg Config
	if err := json.Unmarshal(data, &cfg); err != nil {
		return Config{}, fmt.Errorf("parse config: %w", err)
	}
	if cfg.DataDir == "" {
		cfg.DataDir = "./data"
	}
	if v := strings.ToLower(strings.TrimSpace(os.Getenv("TGBOT_WEBAPP_ENABLED"))); v != "" {
		switch v {
		case "0", "false", "no", "off":
			enabled := false
			cfg.WebApp.Enabled = &enabled
		case "1", "true", "yes", "on":
			enabled := true
			cfg.WebApp.Enabled = &enabled
		default:
			return Config{}, fmt.Errorf("TGBOT_WEBAPP_ENABLED must be a boolean (got %q)", v)
		}
	}
	if v := strings.TrimSpace(os.Getenv("TGBOT_WEBAPP_LISTEN")); v != "" {
		cfg.WebApp.Listen = v
	}
	if v := strings.TrimSpace(os.Getenv("TGBOT_WEBAPP_PUBLIC_URL")); v != "" {
		cfg.WebApp.PublicURL = v
	}
	if v := strings.ToLower(strings.TrimSpace(os.Getenv("TGBOT_WEBAPP_MENU_BUTTON"))); v != "" {
		switch v {
		case "1", "true":
			cfg.WebApp.MenuButton = true
		case "0", "false":
			cfg.WebApp.MenuButton = false
		}
	}
	if err := cfg.WebApp.Validate(); err != nil {
		return Config{}, err
	}
	if v := strings.ToLower(strings.TrimSpace(os.Getenv("TGBOT_LOOP_GUARD"))); v != "" {
		switch v {
		case "0", "false", "no", "off":
			cfg.LoopGuard.Disabled = true
		case "1", "true", "yes", "on":
			cfg.LoopGuard.Disabled = false
		default:
			return Config{}, fmt.Errorf("TGBOT_LOOP_GUARD must be a boolean (got %q)", v)
		}
	}
	if v := strings.TrimSpace(os.Getenv("TGBOT_DAILY_USD_CAP")); v != "" {
		val, err := strconv.ParseFloat(v, 64)
		if err != nil {
			return Config{}, fmt.Errorf("TGBOT_DAILY_USD_CAP: %w", err)
		}
		cfg.UsageCaps.DailyUSD = val
	}
	if v := strings.TrimSpace(os.Getenv("TGBOT_MONTHLY_USD_CAP")); v != "" {
		val, err := strconv.ParseFloat(v, 64)
		if err != nil {
			return Config{}, fmt.Errorf("TGBOT_MONTHLY_USD_CAP: %w", err)
		}
		cfg.UsageCaps.MonthlyUSD = val
	}
	if v := strings.TrimSpace(os.Getenv("TGBOT_DAILY_TOKENS_CAP")); v != "" {
		val, err := strconv.ParseInt(v, 10, 64)
		if err != nil {
			return Config{}, fmt.Errorf("TGBOT_DAILY_TOKENS_CAP: %w", err)
		}
		cfg.UsageCaps.DailyTokens = val
	}
	if v := strings.TrimSpace(os.Getenv("TGBOT_MONTHLY_TOKENS_CAP")); v != "" {
		val, err := strconv.ParseInt(v, 10, 64)
		if err != nil {
			return Config{}, fmt.Errorf("TGBOT_MONTHLY_TOKENS_CAP: %w", err)
		}
		cfg.UsageCaps.MonthlyTokens = val
	}
	if v := strings.TrimSpace(os.Getenv("TGBOT_USAGE_CAP_STOPS")); v != "" {
		cfg.UsageCaps.Stops = strings.ToLower(v)
	}
	if err := cfg.LoopGuard.Validate(); err != nil {
		return Config{}, err
	}
	if err := cfg.UsageCaps.Validate(); err != nil {
		return Config{}, err
	}
	if profile := os.Getenv("TGBOT_PROFILE_DIR"); profile != "" {
		absProfile, profileErr := filepath.Abs(profile)
		absPath, pathErr := filepath.Abs(path)
		absDataDir, dataErr := filepath.Abs(cfg.DataDir)
		if profileErr != nil || pathErr != nil || dataErr != nil ||
			absPath != filepath.Join(absProfile, "bots.json") || absDataDir != filepath.Join(absProfile, "data") {
			return Config{}, errors.New("configuration or dataDir belongs to a different Tgbot profile")
		}
	}
	// Legacy JSON entries have no creation receipt, even if they specify a Telegram ID.
	cfg.Bots = nil
	if _, err := os.Stat(filepath.Join(cfg.DataDir, "credentials", createdRegistry+".enc")); err == nil {
		vault, err := credentials.Open(cfg.DataDir)
		if err != nil {
			return Config{}, err
		}
		registry, err := Projects(vault)
		if err != nil {
			return Config{}, err
		}
		for _, project := range registry {
			item := project.Profile
			item.managedToken = project.Token
			cfg.Bots = append(cfg.Bots, item)
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return Config{}, err
	}
	seen := make(map[string]struct{}, len(cfg.Bots))
	dataPaths := make(map[string]string, len(cfg.Bots))
	for i := range cfg.Bots {
		if err := cfg.Bots[i].ValidateStructure(); err != nil {
			return Config{}, fmt.Errorf("bot %q: %w", cfg.Bots[i].ID, err)
		}
		if _, exists := seen[cfg.Bots[i].ID]; exists {
			return Config{}, fmt.Errorf("duplicate bot id %q", cfg.Bots[i].ID)
		}
		seen[cfg.Bots[i].ID] = struct{}{}
		dataPath, err := filepath.Abs(cfg.Bots[i].DataPath(cfg.DataDir))
		if err != nil {
			return Config{}, fmt.Errorf("bot %q data path: %w", cfg.Bots[i].ID, err)
		}
		if other, exists := dataPaths[dataPath]; exists {
			return Config{}, fmt.Errorf("bots %q and %q share data path %q", other, cfg.Bots[i].ID, dataPath)
		}
		dataPaths[dataPath] = cfg.Bots[i].ID
	}
	return cfg, nil
}

// The old projects.enc mixed imports, same-name adoptions and actual creates.
// Only confirmed bots.createBot results enter this separate encrypted registry.
const createdRegistry = "created-projects"

type Project struct {
	Profile   BotConfig
	Username  string
	ManagerID int64
	Token     string
}

func Projects(v *credentials.Vault) ([]Project, error) {
	var projects []Project
	err := v.Load(createdRegistry, &projects)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if err := normalizeRegistry(v, projects); err != nil {
		return nil, err
	}
	return projects, nil
}

func SaveProjects(v *credentials.Vault, projects []Project) error {
	if err := normalizeRegistry(v, projects); err != nil {
		return err
	}
	return v.Save(createdRegistry, projects)
}

// ValidateUniqueWorkspaces rejects Bots whose workspace paths resolve to the
// same directory. Native Skill discovery is project-scoped, so shared paths
// would expose Bot-private Skills across runtimes.
func ValidateUniqueWorkspaces(projects []Project) error {
	seen := make(map[string]string, len(projects))
	for _, project := range projects {
		workspace, err := canonicalWorkspace(project.Profile.Workspace)
		if err != nil {
			return fmt.Errorf("bot %q workspace: %w", project.Profile.ID, err)
		}
		if other, exists := seen[workspace]; exists {
			return fmt.Errorf("bots %q and %q use the same workspace %q; each Bot needs a separate workspace for private Skills", other, project.Profile.ID, project.Profile.Workspace)
		}
		seen[workspace] = project.Profile.ID
	}
	return nil
}

func canonicalWorkspace(workspace string) (string, error) {
	if strings.TrimSpace(workspace) == "" {
		return "", errors.New("workspace is required")
	}
	absolute, err := filepath.Abs(workspace)
	if err != nil {
		return "", err
	}
	absolute = filepath.Clean(absolute)
	resolved, err := filepath.EvalSymlinks(absolute)
	if err == nil {
		return filepath.Clean(resolved), nil
	}
	if !errors.Is(err, os.ErrNotExist) {
		return "", err
	}
	// The workspace may not exist yet. Resolve the nearest existing ancestor
	// so aliases through symlinked parents still compare as the same path.
	ancestor := absolute
	var suffix []string
	for {
		parent := filepath.Dir(ancestor)
		if parent == ancestor {
			return absolute, nil
		}
		suffix = append(suffix, filepath.Base(ancestor))
		ancestor = parent
		resolved, err = filepath.EvalSymlinks(ancestor)
		if err == nil {
			for i := len(suffix) - 1; i >= 0; i-- {
				resolved = filepath.Join(resolved, suffix[i])
			}
			return filepath.Clean(resolved), nil
		}
		if !errors.Is(err, os.ErrNotExist) {
			return "", err
		}
	}
}

func normalizeRegistry(v *credentials.Vault, projects []Project) error {
	if len(projects) == 0 {
		return nil
	}
	var owner int64
	if err := v.Load("account-owner", &owner); err != nil {
		return fmt.Errorf("verify project owner: %w", err)
	}
	for i, p := range projects {
		name := provider.CanonicalName(p.Profile.Provider)
		if name == "" {
			return fmt.Errorf("bot %q: unsupported provider %q", p.Profile.ID, p.Profile.Provider)
		}
		projects[i].Profile.Provider = name
		id := p.Profile.TelegramID
		if owner <= 0 || p.Profile.OwnerID != owner || id <= 0 || p.ManagerID <= 0 || id == p.ManagerID || p.Username == "" {
			return fmt.Errorf("invalid Tgbot creation record for %q", p.Profile.ID)
		}
	}
	return nil
}

func (b BotConfig) Token() string { return b.managedToken }

func (b BotConfig) Validate() error {
	if err := b.ValidateStructure(); err != nil {
		return err
	}
	if b.Token() == "" {
		return errors.New("missing project credential, run refresh --bot " + b.ID)
	}
	return nil
}

func (b BotConfig) ValidateStructure() error {
	if b.TelegramID <= 0 {
		return errors.New("registered Telegram ID is required")
	}
	return b.ValidateProject()
}

func (b BotConfig) ValidateProject() error {
	if !botIDPattern.MatchString(b.ID) {
		return fmt.Errorf("id must contain only letters, numbers, underscores, and hyphens")
	}
	if b.OwnerID <= 0 {
		return fmt.Errorf("ownerUserId must be a positive Telegram user ID")
	}
	if b.Provider == "" {
		return fmt.Errorf("provider is required")
	}
	if provider.CanonicalName(b.Provider) == "" {
		return fmt.Errorf("unsupported provider %q", b.Provider)
	}
	if b.Workspace == "" {
		return fmt.Errorf("workspace is required")
	}
	if strings.TrimSpace(b.TurnTimeout) != "" {
		duration, err := time.ParseDuration(strings.TrimSpace(b.TurnTimeout))
		if err != nil || duration <= 0 {
			return fmt.Errorf("turnTimeout must be a positive duration (for example 30m)")
		}
	}
	if strings.TrimSpace(b.Timezone) != "" {
		if _, err := time.LoadLocation(strings.TrimSpace(b.Timezone)); err != nil {
			return fmt.Errorf("invalid timezone %q: %w", b.Timezone, err)
		}
	}
	if err := b.LoopGuard.Validate(); err != nil {
		return err
	}
	if err := b.UsageCaps.Validate(); err != nil {
		return err
	}
	if profile := os.Getenv("TGBOT_PROFILE_DIR"); profile != "" && filepath.Base(profile) == "test" {
		return checkTestWorkspace(profile, b.Workspace)
	}
	return nil
}

// Workspaces may be created later. Check every existing component before
// creating files or registering a bot with Telegram.
func checkTestWorkspace(profile, workspace string) error {
	root := filepath.Join(profile, "data", "workspaces")
	rel, err := filepath.Rel(root, workspace)
	if err != nil || !filepath.IsLocal(rel) || rel == "." {
		return fmt.Errorf("test workspace must be a subdirectory of %s", root)
	}
	dir := profile
	for _, part := range strings.Split(filepath.Join("data", "workspaces", rel), string(filepath.Separator)) {
		dir = filepath.Join(dir, part)
		info, err := os.Lstat(dir)
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		if err != nil {
			return err
		}
		if !info.IsDir() {
			return fmt.Errorf("test workspace requires a directory without symlinks: %s", dir)
		}
	}
	return nil
}

func (b BotConfig) DataPath(root string) string { return filepath.Join(root, "bots", b.ID) }
