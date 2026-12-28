package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/gotd/td/telegram/user"
	"github.com/gotd/td/tg"
	"tgbot/internal/config"
	"tgbot/internal/credentials"
	"tgbot/internal/provider"
	"tgbot/internal/supervisor"
	"tgbot/internal/telegram/account"
	"tgbot/internal/telegram/managedbot"
)

type options struct {
	path, appFile, username          string
	telegramName, about, description string
	telegram                         bool
	phone                            bool
	disableManager                   bool
	disableAutoMemory                bool
	changed                          map[string]bool
	profile                          config.BotConfig
}

var openTelegramAccount = account.Open
var createTelegramAuthenticator = authenticator
var ownedTelegramBots = managedbot.Owned
var configureManagerBot = managedbot.Configure
var updateRemoteBotInfo = managedbot.UpdateBotInfo
var deleteRemoteTelegramBot = func(ctx context.Context, api *tg.Client, username string) error {
	return managedbot.DeleteBot(ctx, api, username)
}
var createRemoteProjectBot = func(ctx context.Context, manager managedbot.Manager, api managedbot.API, bots []*tg.User, owner int64, name, username string, reserve func() error) (*tg.User, error) {
	return manager.CreateWithReservation(ctx, api, bots, owner, name, username, reserve)
}

func reserveManagedBotCreation(v *credentials.Vault, manager managedbot.Manager, now time.Time) (managedbot.Manager, error) {
	reserved, err := manager.ReserveCreation(now)
	if err != nil {
		return manager, err
	}
	if err := v.Save("manager", reserved); err != nil {
		return manager, fmt.Errorf("无法保存 Bot 创建频率状态，未发送创建请求: %w", err)
	}
	return reserved, nil
}

var refreshRemoteProjectBot = func(ctx context.Context, manager managedbot.Manager, bots []*tg.User, owner, id int64) (string, error) {
	return manager.Refresh(ctx, bots, owner, id)
}

type controlResult struct {
	Message string
	Bots    []supervisor.Status
}

var controlBotSupervisor = func(dataDir, command, botID string) (controlResult, error) {
	result, err := supervisor.Control(dataDir, command, botID)
	return controlResult{Message: result.Message, Bots: result.Bots}, err
}

func parse(command string, args []string) (options, error) {
	var o options
	f := flag.NewFlagSet(command, flag.ContinueOnError)
	f.StringVar(&o.path, "config", "config/bots.json", "configuration path")
	switch command {
	case "login":
		f.StringVar(&o.appFile, "app-file", "", "Telegram application note containing api_id and api_hash")
		f.BoolVar(&o.phone, "phone", false, "use phone login instead of a QR code")
	case "import":
		return o, errors.New("Tgbot 只管理当前实例创建的 Bot，无法导入已有 Bot")
	case "create", "update":
		f.StringVar(&o.profile.Name, "name", "", "local display name")
		if command == "create" {
			f.StringVar(&o.username, "username", "", "Telegram username ending in bot")
		}
		if command == "update" {
			f.StringVar(&o.telegramName, "telegram-name", "", "Telegram display name")
			f.StringVar(&o.about, "about", "", "Telegram bot about text")
			f.StringVar(&o.description, "description", "", "Telegram bot description")
		}
		f.StringVar(&o.profile.Provider, "provider", "codex", strings.Join(provider.SupportedNames(), ", "))
		f.StringVar(&o.profile.Model, "model", "", "provider model")
		f.StringVar(&o.profile.Soul, "soul", "", "bot instructions")
		f.StringVar(&o.profile.Workspace, "workspace", "", "project directory")
		f.StringVar(&o.profile.Timezone, "timezone", "", "default IANA timezone for schedules")
		f.StringVar(&o.profile.TurnTimeout, "turn-timeout", "", "max duration per provider turn (e.g. 30m)")
		f.StringVar(&o.profile.ID, "bot", "", "local project ID")
		f.BoolVar(&o.profile.Manager, "manager", false, "enable Bot management tools")
		f.BoolVar(&o.profile.AutoMemory, "auto-memory", false, "enable automatic durable memory capture")
		if command == "update" {
			f.BoolVar(&o.disableManager, "no-manager", false, "disable Bot management tools")
			f.BoolVar(&o.disableAutoMemory, "no-auto-memory", false, "disable automatic durable memory capture")
		}
	case "list":
	case "show":
		f.StringVar(&o.profile.ID, "bot", "", "local project ID")
	case "refresh":
		f.StringVar(&o.profile.ID, "bot", "", "local project ID")
	case "delete":
		f.StringVar(&o.profile.ID, "bot", "", "local project ID")
		f.BoolVar(&o.telegram, "telegram", false, "also permanently delete the Telegram Bot through BotFather")
		f.StringVar(&o.username, "confirm", "", "must exactly match the Bot username when --telegram is set")
	case "owned", "manager":
	default:
		return o, errors.New("commands: login, owned, manager, list, show, create, update, refresh, delete")
	}
	if err := f.Parse(args); err != nil {
		return o, err
	}
	if f.NArg() != 0 {
		return o, errors.New("unexpected arguments")
	}
	if o.profile.Manager && o.disableManager {
		return o, errors.New("--manager and --no-manager cannot be used together")
	}
	if o.profile.AutoMemory && o.disableAutoMemory {
		return o, errors.New("--auto-memory and --no-auto-memory cannot be used together")
	}
	if command == "create" || command == "update" {
		name := provider.CanonicalName(o.profile.Provider)
		if name == "" {
			return o, fmt.Errorf("unsupported provider %q", o.profile.Provider)
		}
		o.profile.Provider = name
		o.profile.Model = strings.TrimSpace(o.profile.Model)
	}
	if command == "create" {
		o.username = strings.TrimPrefix(strings.TrimSpace(o.username), "@")
		if o.profile.ID == "" {
			o.profile.ID = strings.ToLower(o.username)
		}
		if o.profile.Name == "" {
			o.profile.Name = o.profile.ID
		}
		if err := managedbot.Validate(o.profile.Name, o.username); err != nil {
			return o, err
		}
	}
	if command == "update" {
		o.changed = make(map[string]bool)
		f.Visit(func(item *flag.Flag) { o.changed[item.Name] = true })
		if o.profile.ID == "" {
			return o, errors.New("--bot is required")
		}
		if !o.hasUpdateFields() {
			return o, errors.New("provide at least one field to update")
		}
	}
	if command == "refresh" && o.profile.ID == "" {
		return o, errors.New("--bot is required")
	}
	if command == "delete" && o.profile.ID == "" {
		return o, errors.New("--bot is required")
	}
	if command == "delete" && o.telegram && o.username == "" {
		return o, errors.New("--confirm @username is required with --telegram")
	}
	if command == "delete" && !o.telegram && o.username != "" {
		return o, errors.New("--confirm is only valid with --telegram")
	}
	if command == "show" && o.profile.ID == "" {
		return o, errors.New("--bot is required")
	}
	return o, nil
}

func admin(command string, args []string) error {
	o, err := parse(command, args)
	if errors.Is(err, flag.ErrHelp) {
		return nil
	}
	if err != nil {
		return err
	}
	if command == "login" {
		if err := config.Init(o.path); err != nil {
			return err
		}
	}
	cfg, err := config.Load(o.path)
	if err != nil {
		return err
	}
	vault, err := credentials.Open(cfg.DataDir)
	if err != nil {
		return err
	}
	var lock io.Closer
	if command == "list" || command == "show" || command == "owned" {
		lock, err = vault.RLock()
	} else {
		lock, err = vault.Lock()
	}
	if err != nil {
		return err
	}
	defer lock.Close()
	projects, err := config.Projects(vault)
	if err != nil {
		return err
	}
	if command == "list" || command == "show" || command == "owned" {
		return reportProjects(projects, cfg, command, o.profile.ID)
	}
	// Resolve every mutation against this profile before opening Telegram.
	index := slices.IndexFunc(projects, func(p config.Project) bool { return p.Profile.ID == o.profile.ID })
	switch command {
	case "update", "refresh", "delete":
		if index < 0 {
			return fmt.Errorf("当前实例没有创建记录，无法管理 %q", o.profile.ID)
		}
	case "create":
		if index >= 0 {
			return errors.New("项目 ID 已存在")
		}
		// A blocked retry should not even open a Telegram session or list Bots.
		var manager managedbot.Manager
		if err := vault.Load("manager", &manager); err != nil {
			return errors.New("请先运行 tgbot manager 绑定 Manager 凭据")
		}
		if err := manager.CheckCreateLimit(time.Now()); err != nil {
			return err
		}
	}
	if command == "update" && !o.hasRemoteUpdateFields() {
		return o.update(context.Background(), vault, cfg, nil, nil, projects, index)
	}
	if command == "delete" && !o.telegram {
		return o.remove(context.Background(), vault, cfg, nil, nil, projects, index)
	}
	var app account.App
	var auth user.Authenticator
	if o.appFile != "" || (command == "login" && os.Getenv("TGBOT_API_ID") != "") {
		app, err = account.ReadApp(o.appFile)
	} else {
		err = vault.Load("application", &app)
	}
	if errors.Is(err, os.ErrNotExist) {
		return errors.New("run tgbot login --app-file <Telegram API.md> first")
	}
	if err != nil {
		return err
	}
	if command == "login" {
		auth, err = createTelegramAuthenticator(o.phone)
		if err != nil {
			return err
		}
		stopSignal := registerQRCleanupOnSignal()
		defer stopSignal()
		defer cleanupQRFiles()
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	u, err := openTelegramAccount(ctx, vault, app, auth)
	if command == "login" && !o.phone {
		fmt.Fprint(os.Stderr, "\033[2J\033[H")
	}
	if err != nil {
		return err
	}
	defer u.Close()
	if command == "login" {
		fmt.Println("Telegram 账号已连接，登录会话已加密保存。")
		return reportProjects(projects, cfg, "list", "")
	}
	if index >= 0 && projects[index].Profile.OwnerID != u.ID() {
		return errors.New("项目属于其他 Telegram 账号")
	}
	bots, err := ownedTelegramBots(ctx, u.API())
	if err != nil {
		return err
	}
	switch command {
	case "manager":
		token, err := secret("已启用 Bot Management Mode 的 Manager Bot Token")
		if err != nil {
			return err
		}
		manager, err := configureManagerBot(ctx, bots, u.ID(), strings.TrimSpace(token))
		if err != nil {
			return err
		}
		for _, project := range projects {
			if project.Profile.TelegramID == manager.ID {
				return errors.New("项目 Bot 不能兼任 Manager Bot")
			}
		}
		var previous managedbot.Manager
		if loadErr := vault.Load("manager", &previous); loadErr != nil && !errors.Is(loadErr, os.ErrNotExist) {
			return fmt.Errorf("读取已有 Bot 创建限流状态: %w", loadErr)
		}
		if previous.OwnerID == manager.OwnerID {
			manager.CreateNotBefore = previous.CreateNotBefore
			manager.CreateAttempts = previous.CreateAttempts
		}
		if err := vault.Save("manager", manager); err != nil {
			return err
		}
		fmt.Println("Manager 凭据已保存，仅用于创建项目 Bot 和获取其 Token。")
		return nil
	case "delete":
		return o.remove(ctx, vault, cfg, u, bots, projects, index)
	case "update":
		return o.update(ctx, vault, cfg, bots, u.API(), projects, index)
	case "create", "refresh":
		return o.register(ctx, vault, cfg, u, bots, projects, index)
	default:
		return errors.New("unknown command")
	}
}

func reportProjects(projects []config.Project, cfg config.Config, command, id string) error {
	if command == "show" {
		for _, project := range projects {
			if project.Profile.ID != id {
				continue
			}
			fmt.Printf("ID: %s\nName: %s\nTelegram: @%s (%d)\nProvider: %s\nModel: %s\nWorkspace: %s\nManager Bot: %t\nAuto Memory: %t\nManager ID: %d\nSoul: %s\n", project.Profile.ID, project.Profile.Name, project.Username, project.Profile.TelegramID, project.Profile.Provider, project.Profile.Model, project.Profile.Workspace, project.Profile.Manager, project.Profile.AutoMemory, project.ManagerID, project.Profile.Soul)
			return nil
		}
		return fmt.Errorf("unknown project bot %q", id)
	}
	if len(projects) == 0 {
		fmt.Println("当前实例由 Tgbot 创建并管理的项目 Bot 共 0 个。")
		return nil
	}
	var running []supervisor.Status
	if result, err := supervisor.Control(cfg.DataDir, "status", ""); err == nil {
		running = result.Bots
	}
	for _, project := range projects {
		state := "not running"
		for _, bot := range running {
			if bot.ID == project.Profile.ID {
				state = bot.State
				break
			}
		}
		fmt.Printf("%-24s %-24s @%-28s %-12s manager=%-5t %s\n", project.Profile.ID, project.Profile.Name, project.Username, project.Profile.Provider, project.Profile.Manager, state)
	}
	return nil
}

func (o options) hasUpdateFields() bool {
	for _, name := range []string{"name", "soul", "provider", "model", "workspace", "timezone", "turn-timeout", "telegram-name", "about", "description", "manager", "no-manager", "auto-memory", "no-auto-memory"} {
		if o.changed[name] {
			return true
		}
	}
	return false
}

func (o options) hasRemoteUpdateFields() bool {
	return o.changed["telegram-name"] || o.changed["about"] || o.changed["description"]
}

func (o options) update(ctx context.Context, v *credentials.Vault, cfg config.Config, bots []*tg.User, api *tg.Client, projects []config.Project, index int) error {
	project := &projects[index]
	if o.changed["name"] {
		if strings.TrimSpace(o.profile.Name) == "" {
			return errors.New("本地显示名称不能为空")
		}
		project.Profile.Name = o.profile.Name
	}
	if o.changed["soul"] {
		project.Profile.Soul = o.profile.Soul
	}
	if o.changed["manager"] {
		project.Profile.Manager = true
	}
	if o.changed["no-manager"] {
		project.Profile.Manager = false
	}
	if o.changed["auto-memory"] {
		project.Profile.AutoMemory = true
	}
	if o.changed["no-auto-memory"] {
		project.Profile.AutoMemory = false
	}
	if o.changed["provider"] && project.Profile.Provider != o.profile.Provider {
		project.Profile.Provider = o.profile.Provider
		project.Profile.Model = ""
	}
	if o.changed["model"] {
		project.Profile.Model = o.profile.Model
	}
	if o.changed["workspace"] {
		if strings.TrimSpace(o.profile.Workspace) == "" {
			return errors.New("workspace 不能为空")
		}
		workspace, err := filepath.Abs(o.profile.Workspace)
		if err != nil {
			return err
		}
		project.Profile.Workspace = workspace
	}
	if o.changed["timezone"] {
		project.Profile.Timezone = strings.TrimSpace(o.profile.Timezone)
	}
	if o.changed["turn-timeout"] {
		project.Profile.TurnTimeout = strings.TrimSpace(o.profile.TurnTimeout)
	}
	if err := project.Profile.ValidateProject(); err != nil {
		return err
	}
	if err := config.ValidateUniqueWorkspaces(projects); err != nil {
		return err
	}
	if o.changed["telegram-name"] || o.changed["about"] || o.changed["description"] {
		if err := updateRemoteBotInfo(ctx, api, bots, project.Profile.TelegramID, o.telegramName, o.about, o.description, o.changed); err != nil {
			return err
		}
	}
	botID := project.Profile.ID
	if err := config.SaveProjects(v, projects); err != nil {
		return fmt.Errorf("Telegram fields may have been updated, but local project settings were not saved: %w", err)
	}
	result, err := controlBotSupervisor(cfg.DataDir, "reload", "")
	if errors.Is(err, os.ErrNotExist) || errors.Is(err, syscall.ECONNREFUSED) {
		fmt.Printf("项目 %s 已更新，服务启动时将加载新配置。\n", botID)
		return nil
	}
	if err != nil {
		return fmt.Errorf("项目已保存，重载失败: %w", err)
	}
	for _, bot := range result.Bots {
		if bot.ID == botID {
			if bot.State != "running" {
				return fmt.Errorf("项目已更新，当前状态 %s: %s", bot.State, bot.Error)
			}
			fmt.Printf("项目 %s 已更新并正在运行。\n", botID)
			return nil
		}
	}
	return errors.New("项目已更新，但 Supervisor 状态中找不到该 Bot")
}

func (o options) remove(ctx context.Context, v *credentials.Vault, cfg config.Config, u account.Session, bots []*tg.User, projects []config.Project, index int) error {
	project := projects[index]
	var target *tg.User
	for _, bot := range bots {
		if bot.ID == project.Profile.TelegramID {
			target = bot
			break
		}
	}
	if o.telegram {
		username := strings.TrimPrefix(strings.TrimSpace(o.username), "@")
		if !strings.EqualFold(username, project.Username) {
			return fmt.Errorf("--confirm must exactly match @%s", project.Username)
		}
		if target != nil {
			if !strings.EqualFold(username, target.Username) {
				return fmt.Errorf("--confirm must exactly match @%s", target.Username)
			}
			if err := deleteRemoteTelegramBot(ctx, u.API(), target.Username); err != nil {
				return err
			}
			remaining, err := ownedTelegramBots(ctx, u.API())
			if err != nil {
				return errors.New("BotFather 删除操作已完成或待确认，但无法刷新账号 Bot 清单。重试相同 delete 命令可完成本地清理。")
			}
			for _, bot := range remaining {
				if bot.ID == target.ID {
					return errors.New("BotFather 确认删除后，该 Bot 仍在账号清单中。项目注册已保留。")
				}
			}
		}
	}
	projects = append(projects[:index], projects[index+1:]...)
	if err := config.SaveProjects(v, projects); err != nil {
		if o.telegram {
			return fmt.Errorf("Telegram Bot was deleted, local registry update failed: %w", err)
		}
		return err
	}
	result, err := controlBotSupervisor(cfg.DataDir, "reload", "")
	if err != nil && !errors.Is(err, os.ErrNotExist) && !errors.Is(err, syscall.ECONNREFUSED) {
		return fmt.Errorf("project removed from registry, service reload failed: %w", err)
	}
	if o.telegram && target != nil {
		fmt.Printf("@%s 已从 Telegram 删除，项目 %s 已从 Tgbot 移除。\n", target.Username, o.profile.ID)
	} else if o.telegram {
		fmt.Printf("Telegram 中已找不到 @%s，项目 %s 的本地注册已清理。\n", project.Username, o.profile.ID)
	} else {
		fmt.Printf("项目 %s 已从 Tgbot 移除，Telegram Bot 和本地项目数据均已保留。\n", o.profile.ID)
	}
	if err == nil {
		for _, bot := range result.Bots {
			if bot.ID == o.profile.ID {
				return fmt.Errorf("registry removed, but runtime still reports %s", bot.State)
			}
		}
	}
	return nil
}

func (o options) register(ctx context.Context, v *credentials.Vault, cfg config.Config, u account.Session, bots []*tg.User, projects []config.Project, index int) error {
	var manager managedbot.Manager
	if err := v.Load("manager", &manager); err != nil {
		return errors.New("请先运行 tgbot manager 绑定 Manager 凭据")
	}
	if index < 0 {
		profile := o.profile
		profile.OwnerID = u.ID()
		if profile.Workspace == "" {
			profile.Workspace = filepath.Join(cfg.DataDir, "workspaces", profile.ID)
		}
		workspace, err := filepath.Abs(profile.Workspace)
		if err != nil {
			return err
		}
		profile.Workspace = workspace
		if err := profile.ValidateProject(); err != nil {
			return err
		}
		prospective := append(append([]config.Project(nil), projects...), config.Project{Profile: profile, Username: o.username, ManagerID: manager.ID})
		if err := config.ValidateUniqueWorkspaces(prospective); err != nil {
			return err
		}
		if err := managedbot.Validate(profile.Name, o.username); err != nil {
			return err
		}
		created, err := createRemoteProjectBot(ctx, manager, u.API(), bots, u.ID(), profile.Name, o.username, func() error {
			_, reserveErr := reserveManagedBotCreation(v, manager, time.Now())
			return reserveErr
		})
		if err != nil {
			var rejection *managedbot.CreateError
			if !errors.As(err, &rejection) || !rejection.Rejected {
				return err
			}
			// Restore the pre-request record only on a definite rejection. A
			// timeout or crash leaves the reservation in place across restarts.
			if rejection.RetryAfter > 0 {
				manager.CreateNotBefore = time.Now().UTC().Add(rejection.RetryAfter + time.Second)
			}
			if saveErr := v.Save("manager", manager); saveErr != nil {
				return fmt.Errorf("%w。保存 Bot 创建限流状态失败: %v", err, saveErr)
			}
			if rejection.RetryAfter > 0 {
				return fmt.Errorf("%w。下次可创建时间为 %s", err, manager.CreateNotBefore.Format(time.RFC3339Nano))
			}
			return err
		}
		profile.TelegramID = created.ID
		index = len(projects)
		projects = append(projects, config.Project{Profile: profile, Username: created.Username, ManagerID: manager.ID})
		// Persist the exact ID before fetching the token. A failed fetch can be
		// retried with refresh, without ever adopting a bot by username.
		if err := config.SaveProjects(v, projects); err != nil {
			return fmt.Errorf("Telegram 已创建 @%s，但创建记录保存失败: %w", created.Username, err)
		}
		bots = append(bots, created)
	}
	project := &projects[index]
	if manager.ID != project.ManagerID {
		return errors.New("Manager 与创建记录不匹配")
	}
	token, err := refreshRemoteProjectBot(ctx, manager, bots, u.ID(), project.Profile.TelegramID)
	if err != nil {
		return fmt.Errorf("%w。请运行 refresh --bot %s", err, project.Profile.ID)
	}
	project.Token = token
	return save(v, cfg.DataDir, projects, project.Profile.ID)
}

func save(v *credentials.Vault, root string, projects []config.Project, id string) error {
	if err := config.SaveProjects(v, projects); err != nil {
		return err
	}
	result, err := controlBotSupervisor(root, "reload", "")
	if errors.Is(err, os.ErrNotExist) || errors.Is(err, syscall.ECONNREFUSED) {
		fmt.Printf("项目 %s 已保存，服务启动时将自动加载。\n", id)
		return nil
	}
	if err != nil {
		return fmt.Errorf("项目已保存，重载失败 %w", err)
	}
	for _, b := range result.Bots {
		if b.ID == id {
			if b.State != "running" {
				return fmt.Errorf("项目已保存，状态 %s %s", b.State, b.Error)
			}
			fmt.Printf("项目 %s 正在运行。\n", id)
			return nil
		}
	}
	return errors.New("项目已保存，请核对服务配置路径")
}
