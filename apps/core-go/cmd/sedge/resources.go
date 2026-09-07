package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/resources"
)

func resourceCommand(args []string, stdout io.Writer) error {
	command := "generate"
	if len(args) > 0 && len(args[0]) > 0 && args[0][0] != '-' {
		command = args[0]
		args = args[1:]
	}
	if command != "generate" && command != "compose" && command != "check" && command != "doctor" {
		return errors.New("resources 子命令应为 generate、compose、check 或 doctor")
	}
	flags := flag.NewFlagSet("resources "+command, flag.ContinueOnError)
	profile := flags.String("profile", "auto", "auto、compact、standard、balanced 或 throughput")
	source := flags.String("source", "", "已有资源 YAML（compose/check/doctor 必需）")
	format := flags.String("format", "yaml", "generate 输出 yaml 或 compose")
	output := flags.String("output", "", "保存为新文件；默认标准输出，拒绝覆盖")
	memory := flags.String("reserve-memory", "0B", "其他服务的内存预留，另加在预设主机余量之上")
	cpu := flags.Float64("reserve-cpus", 0, "其他服务的 CPU 预留")
	scan := flags.Bool("check-scan", false, "仅校验已启用扫描时的资源容量，不修改扫描策略")
	if e := flags.Parse(args); e != nil {
		return e
	}
	if flags.NArg() != 0 {
		return errors.New("unexpected resources arguments")
	}
	if len(args) > 0 && args[0] == "" {
		return errors.New("empty resources argument")
	}
	if command != "generate" {
		unsupported := ""
		flags.Visit(func(f *flag.Flag) {
			if f.Name == "profile" || f.Name == "format" {
				unsupported = f.Name
			}
		})
		if unsupported != "" {
			return fmt.Errorf("%s does not use --%s", command, unsupported)
		}
		if command != "doctor" && *cpu != 0 {
			return errors.New("CPU reservations are checked by generate auto or doctor")
		}
	}
	reserveMemory, e := resources.ParseBytes(*memory)
	if e != nil {
		return e
	}
	reserve := resources.Reservation{Memory: reserveMemory, CPUs: *cpu}
	if e = reserve.Validate(); e != nil {
		return e
	}
	env := resources.EnvironmentOverrides(os.Getenv)
	var raw []byte
	if command == "generate" {
		if *source != "" {
			return errors.New("generate 不读取已有资源文件；请用 compose/check/doctor --source")
		}
		var machine *resources.Machine
		if *profile == "auto" {
			found, e := resources.Detect()
			if e != nil {
				return e
			}
			machine = &found
		}
		proposal, e := resources.Propose(*profile, machine, reserve, *scan)
		if e != nil {
			return e
		}
		effective, e := resources.RuntimeYAML(proposal.Config)
		if e != nil {
			return e
		}
		proposal.Config, e = resources.Resolve(effective, env, *scan)
		if e != nil {
			return e
		}
		if _, overridden := env["SEDGE_HOST_RESERVE"]; overridden {
			if reserveMemory > resources.Bytes(9223372036854775807)-proposal.Config.Resources.HostReserve {
				return errors.New("host reservation overflows")
			}
			proposal.Config.Resources.HostReserve += reserveMemory
		}
		if machine != nil {
			if e = resources.Fits(proposal.Config, *machine, *cpu); e != nil {
				return e
			}
		}
		switch *format {
		case "yaml":
			raw, e = resources.RuntimeYAML(proposal.Config)
		case "compose":
			raw, e = resources.ComposeOverride(proposal.Config)
		default:
			return errors.New("format 应为 yaml 或 compose")
		}
		if e != nil {
			return e
		}
		metadata, _ := json.Marshal(map[string]any{"machine": proposal.Machine, "otherServices": proposal.OtherServices})
		raw = append([]byte("# 安装建议："+string(metadata)+"\n"), raw...)
	} else {
		if *source == "" {
			return errors.New("此子命令需要 --source 资源 YAML")
		}
		if reserveMemory != 0 {
			return errors.New("已有 YAML 的 hostReserve 已固定；内存预留请在 generate 时指定")
		}
		file, e := os.Open(*source)
		if e != nil {
			return errors.New("资源配置文件不可读")
		}
		body, e := io.ReadAll(io.LimitReader(file, 1<<20+1))
		file.Close()
		if e != nil || len(body) > 1<<20 {
			return errors.New("资源配置超过读取上限")
		}
		c, e := resources.Resolve(body, env, *scan)
		if e != nil {
			return e
		}
		switch command {
		case "compose":
			raw, e = resources.ComposeOverride(c)
		case "check":
			raw, e = json.MarshalIndent(map[string]any{"valid": true, "profile": c.Profile, "revision": c.Revision(), "requiredCpus": resources.RequiredCPUs(c), "instanceMemory": c.Resources.MemoryBudget, "hostReserve": c.Resources.HostReserve}, "", "  ")
		case "doctor":
			machine, probeErr := resources.Detect()
			if probeErr != nil {
				return probeErr
			}
			if e = resources.Fits(c, machine, *cpu); e != nil {
				return e
			}
			raw, e = json.MarshalIndent(map[string]any{"valid": true, "fitsVisibleMachine": true, "profile": c.Profile, "revision": c.Revision(), "machine": machine, "reservedCpus": *cpu}, "", "  ")
		}
		if e != nil {
			return e
		}
		raw = append(raw, '\n')
	}
	if *output == "" {
		_, e = stdout.Write(raw)
		return e
	}
	return saveResourceFile(*output, raw)
}
func saveResourceFile(path string, raw []byte) error {
	absolute, e := filepath.Abs(path)
	if e != nil {
		return e
	}
	file, e := os.OpenFile(absolute, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if e != nil {
		return fmt.Errorf("资源输出必须是新文件且父目录已存在：%w", e)
	}
	_, writeErr := file.Write(raw)
	syncErr := file.Sync()
	closeErr := file.Close()
	if e = errors.Join(writeErr, syncErr, closeErr); e != nil {
		os.Remove(absolute)
		return errors.New("资源文件未完整保存")
	}
	return nil
}
