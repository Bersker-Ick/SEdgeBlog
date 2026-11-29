package installation

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"os"
	"time"
)

func (c *Console) failedChange(ctx context.Context, journal changeJournal) bool {
	if err := c.process.Stop(ctx); err != nil {
		return false
	}
	previous, err := c.recoverChange(ctx, journal)
	if err != nil {
		c.mu.Lock()
		c.lastMessage = "配置恢复尚未完成，请保留安装目录并核对更改记录。"
		c.mu.Unlock()
		return false
	}
	c.startPreferred(ctx, previous)
	return true
}

func (c *Console) finishAppliedChange(ctx context.Context, journal changeJournal, state State) bool {
	if !c.startPreferred(ctx, state) {
		return false
	}
	if err := c.completeChange(journal, state); err != nil {
		if stopErr := c.process.Stop(ctx); stopErr != nil {
			slog.Error("installation: failed to stop child after incomplete change", "error", stopErr)
		}
		return false
	}
	return true
}

func (c *Console) configure(w http.ResponseWriter, r *http.Request) {
	session, ok := c.requireControl(w, r)
	if !ok {
		return
	}
	var input struct {
		BaseRevision string   `json:"baseRevision"`
		Settings     Settings `json:"settings"`
	}
	if !readContract(w, r, "InstallationUpdateSchema", &input) {
		return
	}
	if _, err := validateSettings(input.Settings); err != nil {
		consoleError(w, 400, "VALIDATION", "请检查管理地址、独立预览域名和资源档位。")
		return
	}
	if !c.begin() {
		consoleError(w, 409, "BUSY", "另一个维护操作正在执行，请稍后读取状态。")
		return
	}
	defer c.end()
	if _, err := c.readChange(); !errors.Is(err, os.ErrNotExist) {
		consoleError(w, 409, "CHANGE_PENDING", "上一次配置尚待应用或恢复，请先应用服务器资源或恢复上一份配置。")
		return
	}
	state, err := c.store.Load()
	if err != nil || !state.Initialized {
		consoleError(w, 409, "CONFIGURATION", "安装配置无法读取，请先从服务器恢复受管文件。")
		return
	}
	display, revision, site := c.displaySettings(r, state, session)
	if revision != input.BaseRevision {
		consoleError(w, 409, "REVISION_CONFLICT", "配置已被其他操作更新，请重新读取后再保存。")
		return
	}
	if input.Settings.SiteURL == "" && site != nil {
		input.Settings.SiteURL = display.SiteURL
	}
	// Recheck the live owner after receiving and validating the request body.
	if _, ok := c.requireControl(w, r); !ok {
		return
	}
	if session.Purpose == "owner" {
		c.newSession(w, r, "owner", "", session.CSRF, 5*time.Minute)
	}
	ctx, cancel := context.WithTimeout(c.ctx, 2*time.Minute)
	defer cancel()
	if err = c.process.Stop(ctx); err != nil {
		consoleError(w, 503, "STOP_FAILED", "业务服务尚未正常停止，配置未应用。")
		return
	}
	phase := "prepared"
	if c.profile != "" && input.Settings.Profile != c.profile {
		phase = "pending-host"
	}
	journal, err := c.recordChange(ctx, state, input.Settings, phase)
	if err != nil {
		c.startPreferred(ctx, state)
		consoleError(w, 409, "CHANGE_UNAVAILABLE", "无法保存配置恢复记录，原配置已保留，请检查目录与数据库。")
		return
	}
	if site != nil {
		var before map[string]any
		if json.Unmarshal(journal.SiteBefore, &before) != nil || before["title"] != display.SiteTitle || before["siteUrl"] != display.SiteURL {
			if forgetErr := c.forgetChange(); forgetErr != nil {
				slog.Error("installation: failed to remove aborted change journal", "error", forgetErr)
			}
			c.startPreferred(ctx, state)
			consoleError(w, 409, "REVISION_CONFLICT", "站点设置刚刚发生变化，原配置已保留，请重新读取后再保存。")
			return
		}
	}
	updated, err := c.store.Update(state.Revision, input.Settings)
	if err != nil {
		c.failedChange(ctx, journal)
		consoleError(w, 409, "CONFIGURATION", "新配置未能保存，已保留原配置，请检查目录权限和空间。")
		return
	}
	journal.Revision = updated.Revision
	if err = atomicConsoleJSON(c.store.Root, "change-journal.json", journal); err != nil {
		c.failedChange(ctx, journal)
		consoleError(w, 500, "CHANGE_UNAVAILABLE", "配置回执无法保存，请重新读取状态核对恢复结果。")
		return
	}
	if err = c.writeControl(false); err != nil {
		c.failedChange(ctx, journal)
		consoleError(w, 500, "CONTROL_FAILED", "启动记录保存失败，请检查目录后重试。")
		return
	}
	if phase == "pending-host" {
		// Keep both the running environment and database settings at the old
		// revision until the host has applied matching container hard limits.
		c.startPreferred(ctx, updated)
		consoleJSON(w, 200, map[string]any{"revision": updated.Revision, "applied": false, "message": "配置已保存，当前仍使用原设置。请在服务器执行 tools/install/install.py apply-resources <安装目录> 后生效。"})
		return
	}
	if c.writeSite(ctx, updated, journal) == nil && c.finishAppliedChange(ctx, journal, updated) {
		consoleJSON(w, 200, map[string]any{"revision": updated.Revision, "applied": true, "message": "配置已应用。管理地址有变化时，请使用新地址重新登录。"})
		return
	}
	rolledBack := c.failedChange(ctx, journal)
	message := "新配置未通过应用检查，原配置已恢复。请重新读取状态检查业务服务。"
	if !rolledBack {
		message = "新配置未通过检查，恢复操作尚未完成。请保留更改记录并从服务器检查。"
	}
	consoleError(w, 503, "APPLY_FAILED", message)
}

func (c *Console) action(w http.ResponseWriter, r *http.Request) {
	session, ok := c.requireControl(w, r)
	if !ok {
		return
	}
	var input struct {
		Action string `json:"action"`
	}
	if !readContract(w, r, "InstallationActionSchema", &input) {
		return
	}
	if !c.begin() {
		consoleError(w, 409, "BUSY", "另一个维护操作正在执行，请稍后读取状态。")
		return
	}
	defer c.end()
	state, err := c.store.Load()
	if err != nil || !state.Initialized {
		consoleError(w, 409, "CONFIGURATION", "安装配置无法读取，请先从服务器恢复受管文件。")
		return
	}
	if _, ok := c.requireControl(w, r); !ok {
		return
	}
	if session.Purpose == "owner" {
		c.newSession(w, r, "owner", "", session.CSRF, 5*time.Minute)
	}
	ctx, cancel := context.WithTimeout(c.ctx, 2*time.Minute)
	defer cancel()
	if input.Action == "stop" {
		// Persist the user's stop intent before terminating the process. A
		// console crash during shutdown must not restart publishing on reboot.
		if c.writeControl(true) != nil || c.process.Stop(ctx) != nil {
			consoleError(w, 503, "STOP_FAILED", "停止操作尚未完成，请重新读取状态核对。")
			return
		}
		consoleJSON(w, 200, map[string]any{"applied": true, "message": "业务服务已停止。当前维护会话可用于重新启动；过期后需从服务器签发恢复凭证。"})
		return
	}
	if err = c.process.Stop(ctx); err != nil {
		consoleError(w, 503, "STOP_FAILED", "业务服务尚未正常停止，后续操作已暂停。")
		return
	}
	if pending, readErr := c.readChange(); readErr == nil {
		if pending.Phase == "pending-host" && input.Action != "rollback" {
			if c.profile != "" && state.Settings.Profile != c.profile {
				if err := c.writeControl(false); err != nil {
					slog.Error("installation: failed to clear manualStop control file", "error", err)
				}
				c.startPreferred(ctx, state)
				consoleJSON(w, 200, map[string]any{"applied": false, "message": "当前仍使用原设置。请先在服务器应用资源，或恢复上一份配置。"})
				return
			}
			if c.applyHostChange(ctx, pending, state) {
				if err := c.writeControl(false); err != nil {
					consoleError(w, 500, "CONTROL_FAILED", "启动记录保存失败，请检查配置目录。")
					return
				}
				consoleJSON(w, 200, map[string]any{"applied": true, "message": "配置已应用，业务服务已启动。"})
				return
			}
			consoleError(w, 503, "APPLY_FAILED", "服务器资源已调整，但配置应用未完成，请核对检查结果或恢复原资源。")
			return
		}
		state, err = c.recoverChange(ctx, pending)
		if err != nil {
			consoleError(w, 503, "RECOVERY_FAILED", "中断的配置尚未恢复，请从服务器检查更改记录。")
			return
		}
		// Rolling back a pending change has already restored its base.
		if input.Action == "rollback" {
			if err := c.writeControl(false); err != nil {
				consoleError(w, 500, "CONTROL_FAILED", "启动记录保存失败，请检查配置目录。")
				return
			}
			applied := c.startPreferred(ctx, state)
			consoleJSON(w, 200, map[string]any{"applied": applied, "message": "已恢复上一份配置。请核对业务服务及服务器资源档位。"})
			return
		}
	} else if !errors.Is(readErr, os.ErrNotExist) {
		consoleError(w, 503, "RECOVERY_FAILED", "配置更改记录无法读取，请从服务器检查后继续。")
		return
	}
	if input.Action == "rollback" {
		previous, err := c.store.ReadRevision(state.PreviousRevision)
		if err != nil {
			c.startPreferred(ctx, state)
			consoleError(w, 409, "NO_PREVIOUS", "没有可读取的上一份配置，原配置已保留。")
			return
		}
		target := c.rollbackSettings(state, previous)
		phase := "prepared"
		if c.profile != "" && target.Profile != c.profile {
			phase = "pending-host"
		}
		journal, err := c.recordChange(ctx, state, target, phase)
		if err != nil {
			c.startPreferred(ctx, state)
			consoleError(w, 409, "CHANGE_UNAVAILABLE", "无法保存恢复记录，原配置已保留。")
			return
		}
		// Update creates the correct previous-site snapshot even when a title
		// was edited in the full workbench between configuration revisions.
		restored, err := c.store.Update(state.Revision, target)
		if err == nil {
			journal.Revision = restored.Revision
			err = atomicConsoleJSON(c.store.Root, "change-journal.json", journal)
		}
		if err == nil && phase != "pending-host" {
			err = c.writeSite(ctx, restored, journal)
		}
		if err != nil {
			c.failedChange(ctx, journal)
			consoleError(w, 503, "ROLLBACK_FAILED", "配置恢复未完成，已尝试保留原设置，请重新读取状态。")
			return
		}
		state = restored
		if phase == "pending-host" {
			if err := c.writeControl(false); err != nil {
				consoleError(w, 500, "CONTROL_FAILED", "启动记录保存失败，请检查配置目录。")
				return
			}
			c.startPreferred(ctx, state)
			consoleJSON(w, 200, map[string]any{"applied": false, "message": "上一份配置已选定，需在服务器应用对应资源档位后生效。"})
			return
		}
		if c.finishAppliedChange(ctx, journal, state) {
			if err := c.writeControl(false); err != nil {
				consoleError(w, 500, "CONTROL_FAILED", "启动记录保存失败，请检查配置目录。")
				return
			}
			consoleJSON(w, 200, map[string]any{"applied": true, "message": "上一份运行配置和站点设置已恢复，文章与发布记录保持当前数据。"})
			return
		}
		c.failedChange(ctx, journal)
		consoleError(w, 503, "ROLLBACK_FAILED", "恢复后的配置未通过启动检查，请重新读取状态。")
		return
	}
	if err = c.writeControl(false); err != nil {
		consoleError(w, 500, "CONTROL_FAILED", "启动记录保存失败，请检查配置目录。")
		return
	}
	applied := c.startPreferred(ctx, state)
	message := "业务服务已启动。"
	if !applied {
		message = "当前仍需维护，请重新读取检查结果；资源档位变化需在服务器应用。"
	}
	consoleJSON(w, 200, map[string]any{"applied": applied, "mode": c.mode(), "message": message})
}

func (c *Console) applyHostChange(ctx context.Context, journal changeJournal, state State) bool {
	if c.profile != "" && state.Settings.Profile != c.profile {
		return false
	}
	// The previous core may have served ordinary setting updates while the
	// resource change waited for the host. Never undo those updates on a failed
	// apply, and require an explicit new choice if the edited fields conflict.
	info, err := c.inspect(ctx)
	var before, current map[string]any
	if err != nil || info.InstanceID != journal.InstanceID || json.Unmarshal(journal.SiteBefore, &before) != nil || json.Unmarshal(info.SiteSettings, &current) != nil || before["title"] != current["title"] || before["siteUrl"] != current["siteUrl"] {
		_ = c.process.Start(ctx, c.maintenanceEnvironment(state), true)
		return false
	}
	journal.SiteBefore = info.SiteSettings
	journal.Phase = "applying-host"
	if atomicConsoleJSON(c.store.Root, "change-journal.json", journal) != nil {
		return false
	}
	if c.writeSite(ctx, state, journal) == nil && c.finishAppliedChange(ctx, journal, state) {
		return true
	}
	_ = c.process.Stop(ctx)
	if c.restoreJournalSite(ctx, state, journal) != nil {
		return false
	}
	journal.Phase = "pending-host"
	if atomicConsoleJSON(c.store.Root, "change-journal.json", journal) != nil {
		return false
	}
	// Keep the candidate pending so a failed host apply can restore its old
	// containers without losing the operator's requested settings.
	_ = c.process.Start(ctx, c.maintenanceEnvironment(state), true)
	return false
}
