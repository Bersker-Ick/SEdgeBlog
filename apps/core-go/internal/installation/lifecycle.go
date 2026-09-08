package installation

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/resources"
)

func (c *Console) setupEnabled() bool {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.setupAllowed
}

func (c *Console) defaults() Settings {
	profile := c.profile
	if profile == "" {
		profile = "compact"
	}
	return Settings{AdminOrigin: c.options.Origin, SiteTitle: "我的博客", Profile: profile}
}

func (c *Console) displaySettings(r *http.Request, state State, session consoleSession) (Settings, string, map[string]any) {
	settings := state.Settings
	if journal, err := c.readChange(); err == nil && journal.Phase == "pending-host" {
		return settings, state.Revision, nil
	}
	var site map[string]any
	if session.Purpose == "owner" && c.process.Running() {
		ctx, cancel := context.WithTimeout(r.Context(), 4*time.Second)
		defer cancel()
		value, code, err := c.backendJSON(ctx, r, http.MethodGet, "/api/admin/settings", nil)
		if data, ok := value["data"].(map[string]any); err == nil && code == 200 && ok {
			site = data
			if title, ok := data["title"].(string); ok {
				settings.SiteTitle = title
			}
			if siteURL, ok := data["siteUrl"].(string); ok {
				settings.SiteURL = siteURL
			}
		}
	}
	if site == nil {
		return settings, state.Revision, nil
	}
	return settings, tokenHash(state.Revision + "\n" + settings.SiteTitle + "\n" + settings.SiteURL), site
}

func (c *Console) status(w http.ResponseWriter, r *http.Request) {
	state, err := c.store.Load()
	mode := c.mode()
	session, authenticated := c.authority(r, false)
	result := map[string]any{"installed": mode != "setup", "mode": mode, "authenticated": authenticated}
	if !authenticated {
		consoleJSON(w, 200, result)
		return
	}
	settings, revision := c.defaults(), ""
	if err == nil {
		settings, revision, _ = c.displaySettings(r, state, session)
		result["username"] = state.Username
	}
	result["csrfToken"], result["purpose"] = session.CSRF, session.Purpose
	result["settings"], result["revision"] = settings, revision
	result["coreRunning"] = c.process.Mode() == "ready"
	result["processRunning"] = c.process.Running()
	result["authAvailable"] = c.process.Mode() == "ready" || c.process.Mode() == "maintenance"
	result["adminAvailable"] = c.process.AdminAvailable() && c.process.Mode() == "ready"
	result["profileLocked"] = mode == "setup" && c.profile != ""
	checks := []map[string]string{}
	add := func(id, label, state, message string) {
		checks = append(checks, map[string]string{"id": id, "label": label, "state": state, "message": message})
	}
	if mode == "setup" {
		add("configuration", "安装配置", "warning", "完成向导后创建管理员并启动服务。")
	} else if err != nil {
		add("configuration", "安装配置", "error", "受管配置无法读取，请保留原文件并从服务器检查。")
	} else if c.profile != "" && state.Settings.Profile != c.profile {
		add("configuration", "运行资源", "warning", "新资源档位已保存，尚需在服务器执行 apply-resources 才会生效。")
	} else {
		add("configuration", "安装配置", "ok", "配置已保存，历史版本可用于恢复。")
	}
	if journal, journalErr := c.readChange(); journalErr == nil && journal.Phase != "pending-host" {
		add("recovery", "配置恢复", "error", "上一次更改尚未完成，请重新启动以恢复，或从服务器检查更改记录。")
	} else if journalErr == nil && (c.profile == "" || state.Settings.Profile == c.profile) {
		add("recovery", "配置应用", "warning", "待应用的配置尚未完成。站点设置已变更时，请先恢复上一份配置，再重新保存。")
	} else if journalErr != nil && !errors.Is(journalErr, os.ErrNotExist) {
		add("recovery", "配置恢复", "error", "更改记录无法读取，请保留安装目录并从服务器检查。")
	}
	c.mu.RLock()
	lastMessage, stopped := c.lastMessage, c.manualStop
	c.mu.RUnlock()
	if mode == "ready" {
		add("core", "业务服务", "ok", "可以登录工作台并管理内容。")
	} else if c.process.Mode() == "ready" {
		add("core", "业务服务", "ok", "业务服务继续使用原配置；待应用的设置尚未生效。")
	} else if stopped {
		add("core", "业务服务", "warning", "服务已停止，写作和后台任务暂停；可在此重新启动。")
	} else if c.process.Mode() == "maintenance" {
		add("core", "业务服务", "warning", "当前可登录维护和备份，写作、构建及发布暂停；修复配置后重新启动。")
	} else if mode != "setup" {
		if lastMessage == "" {
			lastMessage = "业务服务尚未启动，请检查配置后重试。"
		}
		add("core", "业务服务", "error", lastMessage)
	}
	if c.process.AdminAvailable() {
		add("admin", "写作界面", "ok", "工作台文件可读取。")
	} else {
		add("admin", "写作界面", "warning", "工作台文件不可用。可继续使用本维护页，修复或重新构建核心镜像后再进入工作台。")
	}
	configured := false
	for _, item := range c.options.Environment {
		if value, ok := strings.CutPrefix(item, "SEDGE_EXECUTORS_FILE="); ok && value != "" {
			configured = true
		}
	}
	if !configured {
		add("executors", "构建与素材处理", "warning", "执行器尚未配置，暂不能构建站点或处理新素材；请使用服务器安装入口准备运行环境。")
	} else if c.process.Mode() == "ready" {
		add("executors", "构建与素材处理", "ok", "执行器启动校验已通过。")
	} else {
		add("executors", "构建与素材处理", "warning", "请核对控制器是否运行，以及资源档位、镜像和连接配置是否一致。")
	}
	result["checks"] = checks
	consoleJSON(w, 200, result)
}

func (c *Console) setup(w http.ResponseWriter, r *http.Request) {
	session, ok := c.session(r)
	if !ok || session.Purpose != "setup" || !constantEqual(r.Header.Get("X-CSRF-Token"), session.CSRF) || c.mode() != "setup" {
		consoleError(w, 403, "SETUP_CLOSED", "初始化入口已关闭，或安装会话已失效。")
		return
	}
	var input struct {
		Username string   `json:"username"`
		Password string   `json:"password"`
		Settings Settings `json:"settings"`
	}
	if !readContract(w, r, "InstallationSetupSchema", &input) {
		return
	}
	if _, err := validateSettings(input.Settings); err != nil {
		consoleError(w, 400, "VALIDATION", "请检查管理地址、独立预览域名和资源档位。")
		return
	}
	if c.profile != "" && input.Settings.Profile != c.profile {
		consoleError(w, 409, "RESOURCE_PROFILE", "首次资源档位必须与服务器安装命令准备的运行环境一致。")
		return
	}
	if !c.begin() {
		consoleError(w, 409, "BUSY", "另一个安装或维护操作正在执行，请稍后读取状态。")
		return
	}
	defer c.end()
	ctx, cancel := context.WithTimeout(c.ctx, 2*time.Minute)
	defer cancel()
	state, err := c.store.Load()
	if err == nil && state.Initialized {
		consoleError(w, 409, "SETUP_CLOSED", "管理员已创建，请直接登录。")
		return
	}
	info, inspectErr := c.inspect(ctx)
	if inspectErr != nil {
		consoleError(w, 409, "DATABASE_UNAVAILABLE", "数据库无法检查或正在使用，请保留原文件并检查服务器。")
		return
	}
	if errors.Is(err, os.ErrNotExist) {
		if info.Exists && (!info.Prepared || info.AdminCount != 0) {
			consoleError(w, 409, "EXISTING_INSTANCE", "数据目录已有实例，不能作为新安装覆盖。")
			return
		}
		state, err = c.store.Prepare(input.Settings, input.Username)
	} else if err == nil && (state.Username != input.Username || state.Settings != input.Settings) {
		consoleError(w, 409, "CONFLICT", "已有未完成的初始化，请使用上次保存的账号和配置继续。")
		return
	}
	if err != nil {
		consoleError(w, 409, "CONFIGURATION", "配置目录无法安全写入，请保留已有文件并检查权限和安装记录。")
		return
	}
	environment := c.environment(state)
	if info.AdminCount == 0 {
		if _, err = c.process.Command(ctx, environment, input.Password, "setup", "--username="+input.Username, "--password-file=/dev/stdin"); err != nil {
			consoleError(w, 500, "SETUP_FAILED", "管理员尚未完成初始化。配置已保留，请检查数据目录后继续同一次安装。")
			return
		}
	} else if info.AdminCount != 1 || info.Username != state.Username {
		consoleError(w, 409, "EXISTING_INSTANCE", "数据库账号与安装记录不一致，已停止初始化以保护已有数据。")
		return
	}
	// The pending state precedes setup, so a crash after account creation can be
	// resumed with the original installation credential without resetting it.
	payload, _ := json.Marshal(map[string]any{"settings": state.Settings})
	if _, err = c.process.Command(ctx, environment, string(payload), "instance", "configure", "--db="+c.options.DBPath, "--input-file=/dev/stdin"); err != nil {
		consoleError(w, 500, "SETTINGS_FAILED", "管理员已创建，站点配置尚未保存。请继续同一次安装，不要重新建库。")
		return
	}
	state, err = c.store.Complete()
	if err != nil {
		consoleError(w, 500, "SETUP_PENDING", "管理员已创建，安装回执尚未保存，请保留配置并重试。")
		return
	}
	c.mu.Lock()
	c.setupAllowed = false
	c.mu.Unlock()
	_ = os.Remove(filepath.Join(c.store.Root, "setup-token.json"))
	c.clearSession(w, r)
	applied := c.startPreferred(ctx, state)
	message := "管理员已创建，请登录工作台。"
	if !applied {
		message = "管理员已创建。业务服务尚未恢复，请登录维护页检查配置。"
	}
	consoleJSON(w, 200, map[string]any{"installed": true, "mode": c.mode(), "applied": applied, "message": message})
}

func (c *Console) maintenanceEnvironment(state State) map[string]string {
	env := c.environment(state)
	compact, _ := resources.Preset("compact")
	for key, value := range resources.FrozenEnvironment(compact) {
		env[key] = value
	}
	env["SEDGE_RESOURCES_FILE"] = ""
	env["SEDGE_EXECUTORS_FILE"] = ""
	env["SEDGE_TARGETS_FILE"] = ""
	env["SEDGE_THEME_RUNTIME_DIGEST"] = ""
	env["SEDGE_SMTP_HOST"] = ""
	env["SEDGE_SMTP_FROM"] = ""
	env["SNAPSHOT_INTERVAL_SECONDS"] = "0"
	return env
}

func (c *Console) startPreferred(ctx context.Context, state State) bool {
	if c.process.Running() || ctx.Err() != nil {
		return false
	}
	chosen := state
	if c.profile != "" && state.Settings.Profile != c.profile {
		previous, err := c.store.ReadRevision(state.PreviousRevision)
		if err == nil && previous.Settings.Profile == c.profile {
			chosen = previous
		} else {
			_ = c.process.Start(ctx, c.maintenanceEnvironment(state), true)
			return false
		}
	}
	err := c.process.Start(ctx, c.environment(chosen), false)
	c.mu.Lock()
	c.lastState = &chosen
	if err != nil {
		c.lastMessage = "业务服务启动失败，请检查执行器、资源和配置，再重新启动。"
	} else {
		c.lastMessage = ""
	}
	c.mu.Unlock()
	if err != nil && !c.process.Running() {
		_ = c.process.Start(ctx, c.maintenanceEnvironment(chosen), true)
	}
	return err == nil && c.ready(state)
}

// Run starts after the HTTP listener exists. Failed business dependencies do
// not stop the embedded installation and recovery pages.
func (c *Console) Run(ctx context.Context) {
	if c.begin() {
		state, err := c.store.Load()
		c.mu.RLock()
		stopped := c.manualStop
		c.mu.RUnlock()
		if err == nil && state.Initialized && !stopped {
			journal, journalErr := c.readChange()
			if errors.Is(journalErr, os.ErrNotExist) {
				c.startPreferred(ctx, state)
			} else if journalErr == nil && journal.Phase == "pending-host" {
				if c.profile == "" || state.Settings.Profile == c.profile {
					c.applyHostChange(ctx, journal, state)
				} else {
					c.startPreferred(ctx, state)
				}
			} else if journalErr == nil {
				if restored, recoveryErr := c.recoverChange(ctx, journal); recoveryErr == nil {
					c.startPreferred(ctx, restored)
				} else {
					_ = c.process.Start(ctx, c.maintenanceEnvironment(state), true)
				}
			} else {
				_ = c.process.Start(ctx, c.maintenanceEnvironment(state), true)
			}
		}
		c.end()
	}
	ticker := time.NewTicker(3 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			_ = c.process.Stop(context.Background())
			return
		case <-ticker.C:
			c.mu.RLock()
			wasRunning := c.lastState != nil
			stopped := c.manualStop
			c.mu.RUnlock()
			if !wasRunning || stopped || c.process.Running() || !c.begin() {
				continue
			}
			state, err := c.store.Load()
			if err == nil && state.Initialized {
				_ = c.process.Start(ctx, c.maintenanceEnvironment(state), true)
			}
			c.mu.Lock()
			// Do not retry a broken database or configuration indefinitely. The
			// operator can still change configuration and explicitly restart.
			c.lastState = nil
			c.lastMessage = "业务服务已退出，请登录维护页检查后重新启动。"
			c.mu.Unlock()
			c.end()
		}
	}
}

func (c *Console) writeControl(stopped bool) error {
	if err := atomicConsoleJSON(c.store.Root, "service-control.json", map[string]bool{"stopped": stopped}); err != nil {
		return err
	}
	c.mu.Lock()
	c.manualStop = stopped
	c.mu.Unlock()
	return nil
}
