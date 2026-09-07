package executor

import (
	"context"
	"errors"
	"regexp"

	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/resources"
)

type runtimePinKey struct {
	Client       *Client
	Kind, Digest string
}
type runtimePin struct {
	Image  string
	Limits resources.Executor
}

var fixedRuntimeImage = regexp.MustCompile(`^(sha256:[a-f0-9]{64}|[A-Za-z0-9][A-Za-z0-9./:_-]*@sha256:[a-f0-9]{64})$`)
var runtimeDigest = regexp.MustCompile(`^[a-f0-9]{64}$`)

func (d *Descriptor) AcceptsResourceRevision(revision string) bool {
	if d.ResourceRevision == revision {
		return true
	}
	for _, old := range d.CompatibleResourceRevisions {
		if old == revision {
			return true
		}
	}
	return false
}
func runtimePinFor(d *Descriptor, kind, digest string) (runtimePin, error) {
	if d.SchemaVersion != 2 || !runtimeDigest.MatchString(d.ResourceRevision) {
		return runtimePin{}, errors.New("invalid executor runtime revision")
	}
	for _, v := range d.Executors {
		if v.Kind != kind {
			continue
		}
		image := ""
		if v.ExecutorDigest == digest {
			image = v.Image
		}
		if kind == "media" {
			for _, old := range v.HistoricalExecutors {
				if old.ExecutorDigest == digest {
					image = old.Image
				}
			}
		}
		if !fixedRuntimeImage.MatchString(image) {
			return runtimePin{}, errors.New("configured executor image is unavailable")
		}
		return runtimePin{Image: image, Limits: v.Limits}, nil
	}
	return runtimePin{}, errors.New("configured executor kind is unavailable")
}
func (m *Manager) initializeRuntimePins(ctx context.Context) error {
	pins := map[runtimePinKey]runtimePin{}
	for kind, b := range m.Bindings {
		d, e := b.Client.Runtime(ctx)
		if e != nil {
			return e
		}
		if !d.AcceptsResourceRevision(b.ResourceRevision) {
			return errors.New("configured executor resource revision is unavailable")
		}
		pin, e := runtimePinFor(d, kind, b.ExecutorDigest)
		if e != nil {
			return e
		}
		pins[runtimePinKey{b.Client, kind, b.ExecutorDigest}] = pin
		if kind == "media" {
			for _, v := range d.Executors {
				if v.Kind == kind {
					for _, old := range v.HistoricalExecutors {
						pin, e := runtimePinFor(d, kind, old.ExecutorDigest)
						if e != nil {
							return e
						}
						pins[runtimePinKey{b.Client, kind, old.ExecutorDigest}] = pin
					}
				}
			}
		}
	}
	m.runtimeMu.Lock()
	m.runtimePins = pins
	m.runtimeMu.Unlock()
	return nil
}
func (m *Manager) bindingForEnqueue(ctx context.Context, kind string, b TemplateBinding) (TemplateBinding, error) {
	m.runtimeMu.Lock()
	// Production calls Initialize before opening HTTP. Explicitly constructed
	// managers without Initialize retain the fixed binding (e.g. offline tests).
	initialized := m.runtimePins != nil
	expected, ok := m.runtimePins[runtimePinKey{b.Client, kind, b.ExecutorDigest}]
	m.runtimeMu.Unlock()
	if !initialized {
		return b, nil
	}
	if !ok {
		return b, errors.New("executor binding was not pinned at startup")
	}
	d, e := b.Client.Runtime(ctx)
	if e != nil {
		return b, e
	}
	if !d.AcceptsResourceRevision(b.ResourceRevision) {
		return b, errors.New("executor resource change requires core restart")
	}
	current, e := runtimePinFor(d, kind, b.ExecutorDigest)
	if e != nil {
		return b, e
	}
	if current.Image != expected.Image || !resources.SameExecutionLimits(current.Limits, expected.Limits) {
		return b, errors.New("executor hard limits or image changed; restart required")
	}
	b.ResourceRevision = d.ResourceRevision
	return b, nil
}
