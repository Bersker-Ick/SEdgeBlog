package providers

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"

	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/contracts"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/cryptox"
)

type targetFields Target

func (t *Target) UnmarshalJSON(raw []byte) error {
	var fields targetFields
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if e := decoder.Decode(&fields); e != nil {
		return e
	}
	if decoder.Decode(new(any)) != io.EOF {
		return errors.New("trailing target data")
	}
	value, e := contracts.DecodeJSON(raw)
	if e != nil {
		return e
	}
	ordered, ok := value.(cryptox.OrderedObject)
	if !ok {
		return errors.New("target must be an object")
	}
	canonical, e := cryptox.EncodeLegacyJSON(ordered)
	if e != nil {
		return e
	}
	*t = Target(fields)
	t.originalJSON = string(canonical)
	return nil
}
func (t Target) MarshalJSON() ([]byte, error) {
	current := targetFields(t)
	current.originalJSON = ""
	canonical, e := json.Marshal(current)
	if e != nil {
		return nil, e
	}
	if t.originalJSON != "" {
		var prior targetFields
		if json.Unmarshal([]byte(t.originalJSON), &prior) == nil {
			encoded, e := json.Marshal(prior)
			if e == nil && bytes.Equal(encoded, canonical) {
				return []byte(t.originalJSON), nil
			}
		}
	}
	return canonical, nil
}

// OrderedSnapshot preserves the source configuration's JavaScript key order
// until a semantic target field changes, keeping old capacity receipts valid.
func (t Target) OrderedSnapshot() cryptox.OrderedObject {
	raw, _ := t.MarshalJSON()
	value, _ := contracts.DecodeJSON(raw)
	out, _ := value.(cryptox.OrderedObject)
	return out
}
