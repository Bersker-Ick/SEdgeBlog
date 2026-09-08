package updater

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/updatefeed"
	"io"
	"os"
	"path/filepath"
	"strings"
)

type savedBundle struct {
	ManifestDigest string            `json:"manifestDigest"`
	Bundle         updatefeed.Bundle `json:"bundle"`
	SourceDigest   string            `json:"sourceDigest,omitempty"`
}

func (e *Engine) saveBundle(planID string, bundle updatefeed.Bundle) error {
	if bundle.Release.ManifestDigest == "" {
		return errors.New("verified bundle manifest identity missing")
	}
	profile, _ := json.Marshal(e.Profile)
	return e.Store.Put("plans/"+planID+"/bundle.json", savedBundle{ManifestDigest: bundle.Release.ManifestDigest, Bundle: bundle, SourceDigest: digest(profile)})
}
func (e *Engine) loadBundle(p Plan) (updatefeed.Bundle, error) {
	var saved savedBundle
	if err := e.Store.Read("plans/"+p.PlanID+"/bundle.json", &saved); err != nil {
		return updatefeed.Bundle{}, err
	}
	bundle := saved.Bundle
	bundle.Release.ManifestDigest = saved.ManifestDigest
	if saved.ManifestDigest != p.ManifestDigest {
		return bundle, fault("PLAN_STALE")
	}
	expected, _ := json.Marshal(p.Release)
	actual, _ := json.Marshal(bundle.Release)
	if !bytes.Equal(expected, actual) {
		return bundle, fault("PLAN_STALE")
	}
	if err := e.verifyBundleFiles(bundle); err != nil {
		return bundle, err
	}
	return bundle, nil
}
func (e *Engine) verifyBundleFiles(bundle updatefeed.Bundle) error {
	for _, a := range bundle.Release.Artifacts {
		path := bundle.Artifacts[a.Name]
		if path == "" || !filepath.IsAbs(path) || !strings.HasPrefix(path, e.Store.root+string(os.PathSeparator)) {
			return errors.New("unregistered bundle object")
		}
		resolved, err := filepath.EvalSymlinks(path)
		if err != nil || resolved != path {
			return errors.New("unsafe bundle object")
		}
		f, err := os.Open(path)
		if err != nil {
			return err
		}
		st, err := f.Stat()
		if err != nil || !st.Mode().IsRegular() || st.Size() != a.Length {
			f.Close()
			return errors.New("bundle length mismatch")
		}
		h := sha256.New()
		_, err = io.Copy(h, io.LimitReader(f, a.Length+1))
		f.Close()
		if err != nil || hex.EncodeToString(h.Sum(nil)) != a.SHA256 {
			return errors.New("bundle digest mismatch")
		}
	}
	return nil
}
