package imageprocess

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/assets/protocol"
)

type boundedBuffer struct {
	bytes.Buffer
	Limit    int
	Exceeded bool
}

func (b *boundedBuffer) Write(p []byte) (int, error) {
	n := len(p)
	if b.Len()+n > b.Limit {
		b.Exceeded = true
		return n, errors.New("executor output limit")
	}
	return b.Buffer.Write(p)
}
func boundedCommand(ctx context.Context, command string, args []string, timeout time.Duration) (stdout string, code int, peak int64, err error) {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, command, args...)
	cmd.Env = []string{"PATH=/usr/bin:/bin", "LANG=C", "LC_ALL=C"}
	out := &boundedBuffer{Limit: 65536}
	stderr := &boundedBuffer{Limit: 65536}
	cmd.Stdout = out
	cmd.Stderr = stderr
	cmd.WaitDelay = time.Second
	e := cmd.Run()
	peak = PeakRSSKiB()
	if cmd.ProcessState != nil {
		code = cmd.ProcessState.ExitCode()
	} else {
		code = -1
	}
	if ctx.Err() != nil || out.Exceeded || stderr.Exceeded {
		return "", code, peak, errors.New("media command limit")
	}
	if e != nil {
		var exit *exec.ExitError
		if !errors.As(e, &exit) {
			return "", code, peak, errors.New("media command unavailable")
		}
	}
	return out.String(), code, peak, nil
}
func Inspect(ctx context.Context, path, kind, ffprobe string) (protocol.InspectResult, error) {
	result := protocol.InspectResult{}
	before, e := os.Lstat(path)
	if e != nil || !before.Mode().IsRegular() {
		return result, errors.New("上传文件不完整，请重新选择")
	}
	f, e := os.Open(path)
	if e != nil {
		return result, errors.New("上传文件不完整，请重新选择")
	}
	info, e := f.Stat()
	if e != nil || !os.SameFile(before, info) || !info.Mode().IsRegular() || info.Size() <= 0 || info.Size() > protocol.KindLimit(kind) {
		f.Close()
		return result, errors.New("文件超过该类型的大小限制")
	}
	head := make([]byte, 4096)
	n, _ := io.ReadFull(f, head)
	f.Close()
	result.MIME, result.Ext = protocol.Signature(head[:n])
	if result.MIME == "" {
		return result, errors.New("文件内容与名称或声明类型不符，请重新导出文件")
	}
	found, ok := protocol.Types[result.MIME]
	if !ok || found.Kind != kind {
		return result, errors.New("文件内容与名称或声明类型不符，请重新导出文件")
	}
	if kind == "image" || kind == "pdf" {
		result.PeakRSSKiB = PeakRSSKiB()
		return result, nil
	}
	if ffprobe == "" || !filepath.IsAbs(ffprobe) || filepath.Base(ffprobe) != "ffprobe" {
		return result, errors.New("音视频检查未完成，请检查文件与媒体组件")
	}
	output, code, peak, e := boundedCommand(ctx, ffprobe, []string{"-v", "error", "-protocol_whitelist", "file", "-probesize", "5000000", "-analyzeduration", "5000000", "-show_entries", "format=format_name,duration:stream=codec_type,codec_name,width,height", "-of", "json", "-i", path}, 15*time.Second)
	if e != nil || code != 0 {
		return result, errors.New("音视频检查未完成，请检查文件与媒体组件")
	}
	var data struct {
		Streams []struct {
			CodecType string `json:"codec_type"`
			CodecName string `json:"codec_name"`
			Width     int    `json:"width"`
			Height    int    `json:"height"`
		} `json:"streams"`
		Format struct {
			Duration string `json:"duration"`
		} `json:"format"`
	}
	if json.Unmarshal([]byte(output), &data) != nil {
		return result, errors.New("音视频检查未完成，请重新导出文件")
	}
	duration, _ := strconv.ParseFloat(data.Format.Duration, 64)
	if len(data.Streams) == 0 || duration > 86400 {
		return result, errors.New("音视频容器无效或超出尺寸/时长上限")
	}
	videos, audios := 0, 0
	playable := true
	for _, s := range data.Streams {
		switch s.CodecType {
		case "video":
			videos++
			if s.Width <= 0 || s.Height <= 0 || s.Width > protocol.DimensionLimit || s.Height > protocol.DimensionLimit {
				return result, errors.New("音视频容器无效或超出尺寸/时长上限")
			}
			if result.Width == nil {
				w, h := s.Width, s.Height
				result.Width, result.Height = &w, &h
			}
			allowed := "vp8 vp9 av1"
			if result.MIME == "video/mp4" {
				allowed = "h264"
			}
			if !word(allowed, s.CodecName) {
				playable = false
			}
		case "audio":
			audios++
			allowed := "mp3 aac vorbis opus"
			if kind == "video" {
				allowed = "opus vorbis"
				if result.MIME == "video/mp4" {
					allowed = "aac mp3"
				}
			}
			if !word(allowed, s.CodecName) {
				playable = false
			}
		}
	}
	if kind == "audio" {
		playable = playable && videos == 0 && audios > 0
	} else {
		playable = playable && videos > 0
	}
	result.Playable, result.PeakRSSKiB = playable, peak
	return result, nil
}
func word(words, s string) bool {
	for _, w := range strings.Fields(words) {
		if s == w {
			return true
		}
	}
	return false
}
func Scan(ctx context.Context, path, command, database string) protocol.ScanResult {
	unavailable := func(version string) protocol.ScanResult {
		return protocol.ScanResult{State: "unavailable", Version: version, Message: "附件检查暂不可用，请联系管理员配置扫描组件后重试", PeakRSSKiB: PeakRSSKiB()}
	}
	if !filepath.IsAbs(command) || filepath.Base(command) != "clamscan" || !filepath.IsAbs(database) {
		return unavailable("")
	}
	f, e := os.Lstat(path)
	if e != nil || !f.Mode().IsRegular() || f.Size() <= 0 || f.Size() > protocol.VideoLimit {
		return unavailable("")
	}
	info, e := os.Stat(database)
	if e != nil || !info.IsDir() {
		return unavailable("")
	}
	version, code, _, e := boundedCommand(ctx, command, []string{"--version"}, 10*time.Second)
	if e != nil || code != 0 || !strings.HasPrefix(version, "ClamAV ") {
		return unavailable("")
	}
	label := strings.TrimSpace(version)
	if len(label) > 200 {
		label = label[:200]
	}
	out, code, peak, e := boundedCommand(ctx, command, []string{"--database=" + database, "--no-summary", "--stdout", "--max-filesize=210M", "--max-scansize=256M", "--max-recursion=8", "--max-files=256", "--alert-exceeds-max=yes", "--follow-file-symlinks=0", "--follow-dir-symlinks=0", path}, 60*time.Second)
	if e != nil || code < 0 || code > 1 {
		return unavailable(label)
	}
	if code == 1 {
		return protocol.ScanResult{State: "rejected", Version: label, Message: "附件未通过检查，请移除文件并使用可信来源重新导出", PeakRSSKiB: peak}
	}
	if !strings.HasSuffix(strings.TrimSpace(out), ": OK") {
		return unavailable(label)
	}
	return protocol.ScanResult{State: "clean", Version: label, Message: "", PeakRSSKiB: peak}
}
