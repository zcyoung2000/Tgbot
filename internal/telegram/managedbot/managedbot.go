package managedbot

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	botapi "github.com/go-telegram/bot"
	"github.com/go-telegram/bot/models"
	"github.com/gotd/td/tg"
	"github.com/gotd/td/tgerr"
)

type API interface {
	BotsGetAdminedBots(context.Context) ([]tg.UserClass, error)
	BotsCheckUsername(context.Context, *tg.BotsCheckUsernameRequest) (bool, error)
	BotsCreateBot(context.Context, *tg.BotsCreateBotRequest) (tg.UserClass, error)
}

type botFatherAPI interface {
	ContactsResolveUsername(context.Context, *tg.ContactsResolveUsernameRequest) (*tg.ContactsResolvedPeer, error)
	MessagesGetHistory(context.Context, *tg.MessagesGetHistoryRequest) (tg.MessagesMessagesClass, error)
	MessagesSendMessage(context.Context, *tg.MessagesSendMessageRequest) (tg.UpdatesClass, error)
	MessagesGetBotCallbackAnswer(context.Context, *tg.MessagesGetBotCallbackAnswerRequest) (*tg.MessagesBotCallbackAnswer, error)
}

type Manager struct {
	OwnerID, ID     int64
	Token           string
	CreateNotBefore time.Time   `json:"create_not_before,omitempty"`
	CreateAttempts  []time.Time `json:"create_attempts,omitempty"`
}

// Local policy. Telegram may impose a separate FLOOD_WAIT at any time.
const (
	createWindow = 4 * time.Hour
	createLimit  = 5
)

func (m Manager) CheckCreateLimit(now time.Time) error {
	// Older credentials only have CreateNotBefore. Honor their deadline once.
	retryAt := m.CreateNotBefore
	reason := "Bot 创建冷却中"
	if n := len(m.CreateAttempts); n >= createLimit {
		// Reservations are stored oldest first, including across clock changes.
		available := m.CreateAttempts[n-createLimit].Add(createWindow)
		if available.After(now) && available.After(retryAt) {
			retryAt = available
			reason = fmt.Sprintf("本地 %.0f 小时内的 %d 个 Bot 创建名额已用完", createWindow.Hours(), createLimit)
		}
	}
	if !retryAt.After(now) {
		return nil
	}
	return &CreateError{
		Message:    fmt.Sprintf("%s，请在 %s 后重试", reason, retryAt.Format(time.RFC3339Nano)),
		RetryAfter: retryAt.Sub(now),
	}
}

// ReserveCreation returns a copy so a confirmed rejection can restore the
// original record without disturbing any earlier reservations.
func (m Manager) ReserveCreation(now time.Time) (Manager, error) {
	if err := m.CheckCreateLimit(now); err != nil {
		return m, err
	}
	cutoff := now.Add(-createWindow)
	recent := make([]time.Time, 0, createLimit)
	for _, at := range m.CreateAttempts {
		if at.After(cutoff) {
			recent = append(recent, at)
		}
	}
	m.CreateAttempts = append(recent, now.UTC())
	slices.SortFunc(m.CreateAttempts, time.Time.Compare)
	return m, nil
}

type CreateError struct {
	Message    string
	RetryAfter time.Duration
	Rejected   bool // Telegram confirmed that this request did not create a Bot.
}

func (e *CreateError) Error() string { return e.Message }

func CreateRetryAfter(err error) time.Duration {
	var createErr *CreateError
	if !errors.As(err, &createErr) {
		return 0
	}
	return createErr.RetryAfter
}

func createFloodWait(delay time.Duration) *CreateError {
	return &CreateError{
		Message:    fmt.Sprintf("Telegram 限制了 Bot 创建频率，请等待 %s 后再试", formatWait(int64(delay/time.Second))),
		RetryAfter: delay,
		Rejected:   true,
	}
}

var usernamePattern = regexp.MustCompile("^[a-zA-Z0-9_]{2,29}[bB][oO][tT]$")
var tokenPattern = regexp.MustCompile("^[0-9]+:[a-zA-Z0-9_-]+$")

func Validate(name, username string) error {
	if strings.TrimSpace(name) == "" || utf8.RuneCountInString(name) > 64 {
		return errors.New("Bot 名称应为 1–64 个字符")
	}
	if !usernamePattern.MatchString(username) {
		return errors.New("用户名应为 5–32 位英文字母、数字或下划线，以 bot 结尾")
	}
	return nil
}

func Owned(ctx context.Context, api API) ([]*tg.User, error) {
	users, err := api.BotsGetAdminedBots(ctx)
	if err != nil {
		return nil, fmt.Errorf("无法读取 Telegram 账号名下的 Bot: %w", err)
	}
	var bots []*tg.User
	for _, item := range users {
		if u, ok := item.(*tg.User); ok && u != nil && u.Bot && u.ID > 0 {
			bots = append(bots, u)
		}
	}
	return bots, nil
}

func find(bots []*tg.User, id int64) *tg.User {
	for _, u := range bots {
		if u.ID == id {
			return u
		}
	}
	return nil
}

var client = &http.Client{Timeout: 15 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}

func identify(ctx context.Context, token string) (*models.User, error) {
	if !tokenPattern.MatchString(token) {
		return nil, errors.New("无效的 Bot Token 格式")
	}
	b, err := botapi.New(token, botapi.WithSkipGetMe(), botapi.WithHTTPClient(10*time.Second, client))
	if err != nil {
		return nil, errors.New("Bot 客户端初始化失败")
	}
	me, err := b.GetMe(ctx)
	if err != nil || me == nil || !me.IsBot || me.ID <= 0 || me.ID != b.ID() {
		return nil, errors.New("Telegram getMe 校验失败，请检查 Bot Token 和网络")
	}
	return me, nil
}

func identifyOwned(ctx context.Context, bots []*tg.User, token string) (*tg.User, error) {
	me, err := identify(ctx, token)
	if err != nil {
		return nil, err
	}
	u := find(bots, me.ID)
	if u == nil {
		return nil, errors.New("该 Bot 不属于当前 Telegram 账号")
	}
	return u, nil
}

func UpdateBotInfo(ctx context.Context, api interface {
	BotsSetBotInfo(context.Context, *tg.BotsSetBotInfoRequest) (bool, error)
}, bots []*tg.User, id int64, name, about, description string, changed map[string]bool) error {
	if changed["telegram-name"] && (strings.TrimSpace(name) == "" || utf8.RuneCountInString(name) > 64) {
		return errors.New("Telegram Bot 名称应为 1–64 个字符")
	}
	if changed["about"] && utf8.RuneCountInString(about) > 120 {
		return errors.New("Telegram Bot about 最多 120 个字符")
	}
	if changed["description"] && utf8.RuneCountInString(description) > 512 {
		return errors.New("Telegram Bot description 最多 512 个字符")
	}
	bot := find(bots, id)
	if bot == nil || bot.AccessHash == 0 {
		return errors.New("目标 Bot 不属于当前 Telegram 账号")
	}
	request := &tg.BotsSetBotInfoRequest{LangCode: ""}
	request.SetBot(bot.AsInput())
	if changed["telegram-name"] {
		request.SetName(name)
	}
	if changed["about"] {
		request.SetAbout(about)
	}
	if changed["description"] {
		request.SetDescription(description)
	}
	updated, err := api.BotsSetBotInfo(ctx, request)
	if err != nil {
		return fmt.Errorf("Telegram Bot 信息更新失败: %w", err)
	}
	if !updated {
		return errors.New("Telegram 未接受 Bot 信息更新")
	}
	return nil
}

func Configure(ctx context.Context, bots []*tg.User, owner int64, token string) (Manager, error) {
	u, err := identifyOwned(ctx, bots, token)
	if err != nil {
		return Manager{}, err
	}
	if !u.BotCanManageBots {
		return Manager{}, errors.New("请提供已启用 Bot Management Mode 的 Manager Bot")
	}
	return Manager{OwnerID: owner, ID: u.ID, Token: token}, nil
}

// A username match is never evidence of creation, even for the same manager.
func (m Manager) Create(ctx context.Context, api API, bots []*tg.User, owner int64, name, username string) (*tg.User, error) {
	return m.CreateWithReservation(ctx, api, bots, owner, name, username, nil)
}

// CreateWithReservation calls reserve after all preflight checks, immediately
// before the one RPC that can create a Bot.
func (m Manager) CreateWithReservation(ctx context.Context, api API, bots []*tg.User, owner int64, name, username string, reserve func() error) (*tg.User, error) {
	if err := m.CheckCreateLimit(time.Now()); err != nil {
		return nil, err
	}
	if err := Validate(name, username); err != nil {
		return nil, err
	}
	for _, u := range bots {
		if strings.EqualFold(u.Username, username) {
			return nil, errors.New("该用户名已存在，Tgbot 只管理自己创建的 Bot")
		}
	}
	manager := find(bots, m.ID)
	if m.OwnerID != owner || manager == nil || manager.AccessHash == 0 {
		return nil, errors.New("请先为当前账号运行 tgbot manager")
	}
	me, err := identify(ctx, m.Token)
	if err != nil || me.ID != m.ID || !me.CanManageBots {
		return nil, errors.New("请配置已启用 Bot Management Mode 的 Manager Bot")
	}
	available, err := api.BotsCheckUsername(ctx, &tg.BotsCheckUsernameRequest{Username: username})
	if err != nil {
		if delay, ok := tgerr.AsFloodWait(err); ok {
			return nil, createFloodWait(delay)
		}
		return nil, errors.New("Telegram 用户名可用性检查失败，尚未发送创建请求，请稍后重试")
	}
	if !available {
		return nil, errors.New("该 Telegram 用户名已被占用或不可用，请换一个用户名")
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if reserve != nil {
		if err := reserve(); err != nil {
			return nil, err
		}
	}
	created, err := api.BotsCreateBot(ctx, &tg.BotsCreateBotRequest{Name: name, Username: username, ManagerID: manager.AsInput()})
	if err != nil {
		if delay, ok := tgerr.AsFloodWait(err); ok {
			return nil, createFloodWait(delay)
		}
		if rpc, ok := tgerr.As(err); ok && rpc.Code >= 400 && rpc.Code < 500 {
			rejected := &CreateError{Rejected: true}
			switch rpc.Type {
			case "BOT_CREATE_LIMIT_EXCEEDED":
				rejected.Message = "Telegram Bot 数量已达到当前账号上限，请删除不再使用的 Bot 或使用有更高额度的账号"
			case "USERNAME_OCCUPIED":
				rejected.Message = "Telegram 用户名已被占用，请换一个以 bot 结尾的用户名"
			case "USERNAME_INVALID":
				rejected.Message = "Telegram 判定 Bot 用户名无效，请检查用户名格式"
			case "MANAGER_PERMISSION_MISSING":
				rejected.Message = "Manager Bot 缺少创建 Bot 的权限，请检查 Bot Management Mode"
			default:
				rejected.Message = fmt.Sprintf("Telegram 拒绝创建 Bot (%s)", rpc.Type)
			}
			return nil, rejected
		}
		return nil, errors.New("Telegram 创建请求未确认，Bot 可能已创建。请先检查 Telegram 账号名下的 Bot，再决定是否重试")
	}
	u, ok := created.(*tg.User)
	if !ok || u == nil || !u.Bot || u.ID <= 0 || find(bots, u.ID) != nil || !strings.EqualFold(u.Username, username) {
		return nil, errors.New("Telegram 返回的 Bot 身份不匹配")
	}
	return u, nil
}

func formatWait(seconds int64) string {
	if seconds >= 3600 && seconds%3600 == 0 {
		return fmt.Sprintf("%d 小时", seconds/3600)
	}
	if seconds >= 60 && seconds%60 == 0 {
		return fmt.Sprintf("%d 分钟", seconds/60)
	}
	return fmt.Sprintf("%d 秒", seconds)
}

func (m Manager) Refresh(ctx context.Context, bots []*tg.User, owner, id int64) (string, error) {
	child := find(bots, id)
	if owner != m.OwnerID || child == nil || id == m.ID || find(bots, m.ID) == nil {
		return "", errors.New("Bot ownership changed")
	}
	b, err := botapi.New(m.Token, botapi.WithSkipGetMe(), botapi.WithHTTPClient(10*time.Second, client))
	if err != nil {
		return "", errors.New("管理 Bot 客户端初始化失败")
	}
	token, err := b.GetManagedBotToken(ctx, &botapi.GetManagedBotTokenParams{UserID: id})
	if err != nil {
		return "", fmt.Errorf("Bot %d 已存在，管理 Bot 暂时无法获取 Token，请核对托管关系后重试 refresh", id)
	}
	me, err := identify(ctx, token)
	if err != nil || me.ID != id || !strings.EqualFold(me.Username, child.Username) {
		return "", errors.New("项目 Bot 身份校验失败")
	}
	return token, nil
}
