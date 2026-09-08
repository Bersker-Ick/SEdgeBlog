package installation

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
)

// A configuration spans a private file and three site-settings fields in
// SQLite. Record the previous values before either is changed. No article,
// session, task, media, or publishing record is ever restored by this journal.
type changeJournal struct {
	Version    int             `json:"version"`
	Base       State           `json:"base"`
	Target     Settings        `json:"target"`
	InstanceID string          `json:"instanceId"`
	SiteBefore json.RawMessage `json:"siteBefore"`
	Phase      string          `json:"phase"`
	Revision   string          `json:"revision"`
}

func (c *Console) readChange() (changeJournal, error) {
	var journal changeJournal
	raw, err := c.store.read("change-journal.json")
	if err != nil {
		return journal, err
	}
	if decode(raw, &journal) != nil || journal.Version != 1 || journal.InstanceID == "" || !revisionPattern.MatchString(journal.Base.Revision) || (journal.Revision != "" && !revisionPattern.MatchString(journal.Revision)) || (journal.Phase != "prepared" && journal.Phase != "pending-host" && journal.Phase != "applying-host") || !json.Valid(journal.SiteBefore) {
		return journal, errors.New("configuration journal needs inspection")
	}
	if _, err := validateSettings(journal.Target); err != nil {
		return journal, err
	}
	base, err := c.store.ReadRevision(journal.Base.Revision)
	if err != nil || base.Settings != journal.Base.Settings {
		return journal, errors.New("configuration journal base is unavailable")
	}
	return journal, nil
}

func (c *Console) recordChange(ctx context.Context, base State, target Settings, phase string) (changeJournal, error) {
	if _, err := c.store.read("change-journal.json"); !errors.Is(err, os.ErrNotExist) {
		return changeJournal{}, errors.New("another configuration change needs recovery")
	}
	info, err := c.inspect(ctx)
	if err != nil || !info.Exists || info.AdminCount < 1 || !json.Valid(info.SiteSettings) {
		return changeJournal{}, errors.New("existing site settings cannot be checked")
	}
	journal := changeJournal{Version: 1, Base: base, Target: target, InstanceID: info.InstanceID, SiteBefore: info.SiteSettings, Phase: phase}
	if err = atomicConsoleJSON(c.store.Root, "change-journal.json", journal); err != nil {
		return journal, err
	}
	return journal, nil
}

func (c *Console) forgetChange() error {
	if err := os.Remove(filepath.Join(c.store.Root, "change-journal.json")); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return syncDirectory(c.store.Root)
}

func (c *Console) writeSite(ctx context.Context, state State, journal changeJournal) error {
	var previous map[string]any
	if json.Unmarshal(journal.SiteBefore, &previous) != nil {
		return errors.New("previous site settings are unavailable")
	}
	info, err := c.inspect(ctx)
	if err != nil || info.InstanceID != journal.InstanceID {
		return errors.New("database instance changed during configuration")
	}
	payload, _ := json.Marshal(map[string]any{"settings": journal.Target, "expectedTitle": previous["title"], "expectedSiteUrl": previous["siteUrl"]})
	_, err = c.process.Command(ctx, c.environment(state), string(payload), "instance", "configure", "--db="+c.options.DBPath, "--input-file=/dev/stdin")
	return err
}

func (c *Console) restoreJournalSite(ctx context.Context, state State, journal changeJournal) error {
	info, err := c.inspect(ctx)
	if err != nil || info.InstanceID != journal.InstanceID {
		return errors.New("database instance changed during recovery")
	}
	// Only undo settings while all writers are stopped and no request could
	// observe a successful apply. The complete object preserves custom fields.
	_, err = c.process.Command(ctx, c.environment(state), string(journal.SiteBefore), "instance", "restore-settings", "--db="+c.options.DBPath, "--input-file=/dev/stdin")
	return err
}

func (c *Console) recoverChange(ctx context.Context, journal changeJournal) (State, error) {
	if c.process.Running() {
		return State{}, errors.New("stop core before configuration recovery")
	}
	state, err := c.store.Load()
	if err != nil {
		return state, err
	}
	if state.Revision != journal.Base.Revision {
		if state.PreviousRevision != journal.Base.Revision {
			return state, errors.New("configuration moved beyond the interrupted change")
		}
		state, err = c.store.Rollback(state.Revision)
		if err != nil {
			return state, err
		}
	}
	if journal.Phase != "pending-host" {
		if err = c.restoreJournalSite(ctx, state, journal); err != nil {
			return state, err
		}
	}
	return state, c.forgetChange()
}

func (c *Console) completeChange(journal changeJournal, state State) error {
	journal.Revision = state.Revision
	if err := atomicConsoleJSON(c.store.Root, "last-change.json", journal); err != nil {
		return err
	}
	return c.forgetChange()
}

func (c *Console) rollbackSettings(current, previous State) Settings {
	target := previous.Settings
	raw, err := c.store.read("last-change.json")
	if err != nil {
		return target
	}
	var last changeJournal
	var site map[string]any
	if decode(raw, &last) == nil && last.Revision == current.Revision && last.Base.Revision == previous.Revision && json.Unmarshal(last.SiteBefore, &site) == nil {
		if title, ok := site["title"].(string); ok {
			target.SiteTitle = title
		}
		if siteURL, ok := site["siteUrl"].(string); ok {
			target.SiteURL = siteURL
		}
	}
	return target
}
