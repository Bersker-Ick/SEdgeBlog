package database

import "encoding/json"

// ReleaseBundleRefs lists the content and comment identities a frozen release
// bundle carries. It only reads structure, so an unreadable bundle is reported
// instead of silently producing an incomplete reference index.
func ReleaseBundleRefs(bundle string) (contents, comments []string, err error) {
	var raw struct {
		Contents []struct {
			ID       string `json:"id"`
			Snapshot struct {
				Comments []struct {
					ID string `json:"id"`
				} `json:"comments"`
			} `json:"snapshot"`
		} `json:"contents"`
	}
	if err = json.Unmarshal([]byte(bundle), &raw); err != nil {
		return nil, nil, err
	}
	contents = make([]string, 0, len(raw.Contents))
	for _, c := range raw.Contents {
		if c.ID != "" {
			contents = append(contents, c.ID)
		}
		for _, comment := range c.Snapshot.Comments {
			if comment.ID != "" {
				comments = append(comments, comment.ID)
			}
		}
	}
	return contents, comments, nil
}

// ReleaseThemeSummary re-encodes only the frozen theme snapshot. The release
// list reads this instead of the full bundle, which carries every content body.
func ReleaseThemeSummary(bundle string) (string, error) {
	var raw struct {
		Theme json.RawMessage `json:"theme"`
	}
	if err := json.Unmarshal([]byte(bundle), &raw); err != nil {
		return "", err
	}
	if len(raw.Theme) == 0 {
		return "null", nil
	}
	return string(raw.Theme), nil
}
