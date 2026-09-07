// Package protocol contains the small, secret-free file protocol shared by the
// resident asset service and the isolated media executors. No native decoder is
// imported by this package.
package protocol

import (
	"encoding/json"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/contracts"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/cryptox"
)

const ImageLimit int64 = 15 << 20
const AudioLimit int64 = 50 << 20
const VideoLimit int64 = 200 << 20
const PDFLimit int64 = 30 << 20
const OutputLimit int64 = 80 << 20
const PixelLimit int64 = 40_000_000
const DimensionLimit = 16384
const PartBytes int64 = 5 << 20

type Crop struct {
	Left   int `json:"left"`
	Top    int `json:"top"`
	Width  int `json:"width"`
	Height int `json:"height"`
}
type ImageRecipe struct {
	Rotation    int    `json:"rotation"`
	Crop        *Crop  `json:"crop"`
	Widths      []int  `json:"widths"`
	Format      string `json:"format"`
	Quality     int    `json:"quality"`
	ColourSpace string `json:"colourSpace"`
	Metadata    string `json:"metadata"`
}
type ImageRequest struct {
	SchemaVersion int         `json:"schemaVersion"`
	Recipe        ImageRecipe `json:"recipe"`
}
type LegacyImageRequest struct {
	SchemaVersion    int         `json:"schemaVersion"`
	ProcessorVersion string      `json:"processorVersion"`
	Recipe           ImageRecipe `json:"recipe"`
}
type InspectRequest struct {
	SchemaVersion      int    `json:"schemaVersion"`
	Kind               string `json:"kind"`
	ScanPolicyRevision int64  `json:"scanPolicyRevision"`
}
type ScanRequest struct {
	SchemaVersion      int   `json:"schemaVersion"`
	ScanPolicyRevision int64 `json:"scanPolicyRevision"`
}
type ImageFile struct {
	Name   string `json:"name"`
	Role   string `json:"role"`
	MIME   string `json:"mime"`
	Width  int    `json:"width"`
	Height int    `json:"height"`
	Size   int64  `json:"size"`
	SHA256 string `json:"sha256"`
}
type ImageResult struct {
	ProcessorVersion string      `json:"processorVersion"`
	Width            int         `json:"width"`
	Height           int         `json:"height"`
	Animated         bool        `json:"animated"`
	PeakRSSKiB       int64       `json:"peakRssKiB"`
	Files            []ImageFile `json:"files"`
}
type InspectResult struct {
	MIME       string `json:"mime"`
	Ext        string `json:"ext"`
	Playable   bool   `json:"playable"`
	Width      *int   `json:"width"`
	Height     *int   `json:"height"`
	PeakRSSKiB int64  `json:"peakRssKiB"`
}
type ScanResult struct {
	State      string `json:"state"`
	Version    string `json:"version"`
	Message    string `json:"message"`
	PeakRSSKiB int64  `json:"peakRssKiB"`
}

func ParseRecipe(raw any) (ImageRecipe, cryptox.OrderedObject, error) {
	o, e := contracts.ParseObject("ImageRecipeSchema", raw)
	if e != nil {
		return ImageRecipe{}, nil, e
	}
	b, e := cryptox.EncodeLegacyJSON(o)
	if e != nil {
		return ImageRecipe{}, nil, e
	}
	var r ImageRecipe
	e = json.Unmarshal(b, &r)
	return r, o, e
}
