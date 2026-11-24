package main

import (
	"bufio"
	"context"
	"encoding/csv"
	"encoding/hex"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"

	"simsonn-pedal-box/internal/pedal"
)

var version = "0.1.9"

func main() {
	if len(os.Args) < 2 {
		usage()
		os.Exit(2)
	}
	var err error
	switch os.Args[1] {
	case "info":
		err = cmdInfo(os.Args[2:])
	case "interfaces":
		err = cmdInterfaces(os.Args[2:])
	case "dump":
		err = cmdDump(os.Args[2:])
	case "monitor":
		err = cmdMonitor(os.Args[2:])
	case "config":
		err = cmdConfig(os.Args[2:])
	case "calibrate":
		err = cmdCalibrate(os.Args[2:])
	case "curve":
		err = cmdCurve(os.Args[2:])
	case "deadband":
		err = cmdDeadband(os.Args[2:])
	case "probe":
		err = cmdProbe(os.Args[2:])
	case "save":
		err = cmdSave(os.Args[2:])
	case "raw":
		err = cmdRaw(os.Args[2:])
	case "replay":
		err = cmdReplay(os.Args[2:])
	case "sniff":
		err = cmdSniff(os.Args[2:])
	case "version", "--version", "-v":
		fmt.Println(version)
	case "help", "--help", "-h":
		usage()
	default:
		usage()
		err = fmt.Errorf("unknown command %q", os.Args[1])
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		os.Exit(1)
	}
}

func usage() {
	fmt.Fprint(os.Stderr, `pedalctl - SIMSONN Plus X diagnostic tool

Usage:
  pedalctl <command> [flags]

Commands:
  info        list interfaces and try to read device state
  interfaces  list candidate HID interfaces
  dump        write a diagnostic ZIP (config, trace, interfaces)
  monitor     print live read_output samples as CSV
  probe       show the detected live source and one parsed sample
  config      decode a saved config.bin (no device needed)
  calibrate   capture min/max, optionally apply and save
  curve       set an 11-point curve, optionally apply and save
  deadband    set a response window (--start/--end) or raw deadband bytes
  save        apply a saved config.bin (write-allowlisted fields only)
  raw         send a raw report and print the reply hex
  sniff       read unsolicited HID input reports (no writes)
  replay      summarize a trace.jsonl produced by --trace

Common device flags:
  --sim                 use the simulator
  --path PATH           open a specific HID path
  --serial SERIAL       select by serial number
  --pid LIST            comma-separated PIDs (default Plus X family)
  --timeout DURATION    per-command timeout (default 750ms)
  --trace FILE          append JSONL USB trace
  --backup DIR          backup directory
  --poll HZ             live polling rate (default 100)

Examples:
  pedalctl info
  pedalctl info --sim
  pedalctl dump --out ./diag
  pedalctl monitor --sim --seconds 3
  pedalctl calibrate --sim --seconds 5 --apply
  pedalctl curve --sim --pedal brake --points 0,10,20,30,40,50,60,70,80,90,100 --apply
`)
}

type openFlags struct {
	sim     bool
	simAuto bool
	path    string
	serial  string
	pids    string
	timeout time.Duration
	trace   string
	backup  string
	poll    int
}

func (o *openFlags) bind(fs *flag.FlagSet) {
	fs.BoolVar(&o.sim, "sim", false, "use the simulator")
	fs.BoolVar(&o.simAuto, "sim-auto", false, "sweep simulated pedals automatically")
	fs.StringVar(&o.path, "path", "", "HID path")
	fs.StringVar(&o.serial, "serial", "", "serial number")
	fs.StringVar(&o.pids, "pid", "", "comma-separated PIDs")
	fs.DurationVar(&o.timeout, "timeout", pedal.DefaultTimeout, "command timeout")
	fs.StringVar(&o.trace, "trace", "", "trace JSONL file")
	fs.StringVar(&o.backup, "backup", pedal.DefaultBackupDir(), "backup directory")
	fs.IntVar(&o.poll, "poll", pedal.DefaultPollRateHz, "poll rate in Hz")
}

func (o *openFlags) open() (*pedal.Session, error) {
	var pids []uint16
	if o.pids != "" {
		for _, s := range strings.Split(o.pids, ",") {
			s = strings.TrimSpace(s)
			if s == "" {
				continue
			}
			v, err := strconv.ParseUint(strings.TrimPrefix(s, "0x"), 16, 16)
			if err != nil {
				return nil, fmt.Errorf("bad PID %q", s)
			}
			pids = append(pids, uint16(v))
		}
	}
	s, err := pedal.OpenSession(pedal.SessionOptions{
		Open: pedal.OpenOptions{
			Sim:     o.sim,
			Path:    o.path,
			Serial:  o.serial,
			PIDs:    pids,
			Timeout: o.timeout,
			Trace:   pedal.NewTrace(),
		},
		BackupDir: o.backup,
		PollHz:    o.poll,
		TraceFile: o.trace,
	})
	if err != nil {
		return nil, err
	}
	if o.simAuto {
		if err := s.SetSimAuto(true); err != nil {
			_ = s.Close()
			return nil, err
		}
	}
	return s, nil
}

func cmdInterfaces(args []string) error {
	fs := flag.NewFlagSet("interfaces", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	if err := fs.Parse(args); err != nil {
		return err
	}
	list, err := pedal.ListInterfaces()
	if err != nil {
		return err
	}
	return printJSON(list)
}

func cmdInfo(args []string) error {
	fs := flag.NewFlagSet("info", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	var o openFlags
	o.bind(fs)
	noOpen := fs.Bool("no-open", false, "only enumerate interfaces")
	if err := fs.Parse(args); err != nil {
		return err
	}
	list, listErr := pedal.ListInterfaces()
	out := map[string]any{"interfaces": list, "version": version}
	if listErr != nil {
		out["interfaceError"] = listErr.Error()
	}
	if !*noOpen {
		s, err := o.open()
		if err != nil {
			out["error"] = err.Error()
		} else {
			defer s.Close()
			out["state"] = s.State()
		}
	}
	if err := printJSON(out); err != nil {
		return err
	}
	if listErr != nil {
		return listErr
	}
	return nil
}

func cmdProbe(args []string) error {
	fs := flag.NewFlagSet("probe", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	var o openFlags
	o.bind(fs)
	seconds := fs.Duration("seconds", 4*time.Second, "poll duration")
	if err := fs.Parse(args); err != nil {
		return err
	}
	s, err := o.open()
	if err != nil {
		return err
	}
	defer s.Close()
	s.StartPolling()
	defer s.StopPolling()
	time.Sleep(*seconds)
	last, at := s.LastOutput()
	out := map[string]any{
		"liveSource": s.State().Info.LiveSource,
		"at":         at,
		"sample":     last,
	}
	return printJSON(out)
}

func cmdDump(args []string) error {
	fs := flag.NewFlagSet("dump", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	var o openFlags
	o.bind(fs)
	out := fs.String("out", ".", "output directory")
	if err := fs.Parse(args); err != nil {
		return err
	}
	s, err := o.open()
	if err != nil {
		return err
	}
	defer s.Close()
	path, err := s.WriteDiagnosticBundle(*out, version)
	if err != nil {
		return err
	}
	fmt.Println(path)
	return nil
}

func cmdMonitor(args []string) error {
	fs := flag.NewFlagSet("monitor", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	var o openFlags
	o.bind(fs)
	seconds := fs.Float64("seconds", 0, "stop after N seconds (0 = until Ctrl-C)")
	jsonl := fs.Bool("jsonl", false, "emit JSONL instead of CSV")
	raw := fs.Bool("raw-flag", false, "include the per-record flag")
	if err := fs.Parse(args); err != nil {
		return err
	}
	s, err := o.open()
	if err != nil {
		return err
	}
	defer s.Close()
	s.StartPolling()

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if *seconds > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, time.Duration(*seconds*float64(time.Second)))
		defer cancel()
	}
	var w *csv.Writer
	if !*jsonl {
		w = csv.NewWriter(os.Stdout)
		header := []string{"time", "seq", "a0", "b0", "a1", "b1", "a2", "b2"}
		if *raw {
			header = append(header, "f0", "f1", "f2")
		}
		_ = w.Write(header)
		w.Flush()
	}
	enc := json.NewEncoder(os.Stdout)
	ticker := time.NewTicker(20 * time.Millisecond)
	defer ticker.Stop()
	var lastAt time.Time
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-ticker.C:
			o, at := s.LastOutput()
			if at.IsZero() || at.Equal(lastAt) {
				continue
			}
			lastAt = at
			if *jsonl {
				_ = enc.Encode(map[string]any{
					"t": at, "seq": o.Seq,
					"a": [3]int16{o.Pedals[0].A, o.Pedals[1].A, o.Pedals[2].A},
					"b": [3]int16{o.Pedals[0].B, o.Pedals[1].B, o.Pedals[2].B},
				})
				continue
			}
			row := []string{
				at.Format(time.RFC3339Nano), strconv.Itoa(int(o.Seq)),
				strconv.Itoa(int(o.Pedals[0].A)), strconv.Itoa(int(o.Pedals[0].B)),
				strconv.Itoa(int(o.Pedals[1].A)), strconv.Itoa(int(o.Pedals[1].B)),
				strconv.Itoa(int(o.Pedals[2].A)), strconv.Itoa(int(o.Pedals[2].B)),
			}
			if *raw {
				row = append(row,
					strconv.Itoa(int(o.Pedals[0].Flag)),
					strconv.Itoa(int(o.Pedals[1].Flag)),
					strconv.Itoa(int(o.Pedals[2].Flag)))
			}
			_ = w.Write(row)
			w.Flush()
		}
	}
}

func cmdConfig(args []string) error {
	fs := flag.NewFlagSet("config", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	file := fs.String("file", "", "config.bin to decode")
	hexDump := fs.Bool("hex", false, "also print annotated hex")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *file == "" {
		return fmt.Errorf("--file is required")
	}
	raw, err := os.ReadFile(*file)
	if err != nil {
		return err
	}
	cfg, err := pedal.NewConfig(raw)
	if err != nil {
		return err
	}
	if err := printJSON(cfg.Summary()); err != nil {
		return err
	}
	if *hexDump {
		fmt.Print(pedal.AnnotatedHex(raw))
	}
	return nil
}

func cmdCalibrate(args []string) error {
	fs := flag.NewFlagSet("calibrate", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	var o openFlags
	o.bind(fs)
	seconds := fs.Float64("seconds", 5, "capture duration")
	source := fs.String("source", "", "angle,pressure per pedal, e.g. angle,pressure,angle (default from session)")
	apply := fs.Bool("apply", false, "apply calibration and save")
	both := fs.Bool("both-slots", false, "deprecated: calibration always writes both raw and output slots")
	if err := fs.Parse(args); err != nil {
		return err
	}
	s, err := o.open()
	if err != nil {
		return err
	}
	defer s.Close()
	if *source != "" {
		parts := strings.Split(*source, ",")
		for i, p := range parts {
			if i >= pedal.PedalCount {
				break
			}
			switch strings.TrimSpace(p) {
			case "angle", "a":
				_ = s.SetSource(pedal.Pedal(i), pedal.SourceAngle)
			case "pressure", "b":
				_ = s.SetSource(pedal.Pedal(i), pedal.SourcePressure)
			case "auto":
				_ = s.SetSource(pedal.Pedal(i), pedal.SourceAuto)
			default:
				return fmt.Errorf("bad source %q", p)
			}
		}
	}
	if err := s.StartCalibration(); err != nil {
		return err
	}
	s.StartPolling()
	fmt.Fprintf(os.Stderr, "capturing for %.1fs; press all pedals...\n", *seconds)
	time.Sleep(time.Duration(*seconds * float64(time.Second)))
	results, err := s.FinishCalibration()
	if err != nil {
		return err
	}
	if err := printJSON(results); err != nil {
		return err
	}
	if !*apply {
		return nil
	}
	applied, err := s.ApplyCalibration(results, *both)
	if err != nil {
		return err
	}
	if applied == 0 {
		return pedal.ErrNoMovement
	}
	res, err := s.Save(context.Background())
	if err != nil {
		return err
	}
	return printJSON(map[string]any{"applied": applied, "save": res})
}

func cmdCurve(args []string) error {
	fs := flag.NewFlagSet("curve", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	var o openFlags
	o.bind(fs)
	p := fs.String("pedal", "throttle", "throttle|brake|clutch")
	points := fs.String("points", "", "comma-separated 11 points, 0..100")
	apply := fs.Bool("apply", false, "save to flash after applying")
	both := fs.Bool("both-slots", false, "also write the raw axis slot (0/1/2)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	ped, err := parsePedal(*p)
	if err != nil {
		return err
	}
	pts, err := parsePoints(*points)
	if err != nil {
		return err
	}
	s, err := o.open()
	if err != nil {
		return err
	}
	defer s.Close()
	if err := s.SetCurve(ped, pts, *both); err != nil {
		return err
	}
	if err := printJSON(s.State().Diff); err != nil {
		return err
	}
	if *apply {
		res, err := s.Save(context.Background())
		if err != nil {
			return err
		}
		return printJSON(res)
	}
	return nil
}

func cmdDeadband(args []string) error {
	fs := flag.NewFlagSet("deadband", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	var o openFlags
	o.bind(fs)
	p := fs.String("pedal", "throttle", "throttle|brake|clutch")
	left := fs.Int("left", -1, "raw left deadband byte (0..255)")
	right := fs.Int("right", -1, "raw right deadband byte (0..255)")
	start := fs.Int("start", -1, "response start percent (0..99)")
	end := fs.Int("end", -1, "response end percent (1..100)")
	apply := fs.Bool("apply", false, "save to flash after applying")
	both := fs.Bool("both-slots", false, "also write the raw axis slot (0/1/2)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	ped, err := parsePedal(*p)
	if err != nil {
		return err
	}
	s, err := o.open()
	if err != nil {
		return err
	}
	defer s.Close()
	if *start >= 0 || *end >= 0 {
		if *start < 0 || *end < 0 {
			return fmt.Errorf("--start and --end must be used together")
		}
		if *start >= *end || *start < 0 || *end > 100 {
			return fmt.Errorf("need 0 <= start < end <= 100")
		}
		if err := s.SetDeadbandWindow(ped, *start, *end, *both); err != nil {
			return err
		}
		if err := printJSON(s.State().Diff); err != nil {
			return err
		}
		if *apply {
			res, err := s.Save(context.Background())
			if err != nil {
				return err
			}
			return printJSON(res)
		}
		return nil
	}
	cur := s.State().Config.Axes[ped.RawAxis()]
	l, r := *left, *right
	if l < 0 {
		l = int(cur.LeftDeadband)
	}
	if r < 0 {
		r = int(cur.RightDeadband)
	}
	if l < 0 || l > 255 || r < 0 || r > 255 {
		return fmt.Errorf("deadbands must be 0..255")
	}
	if err := s.SetDeadbands(ped, uint8(l), uint8(r), *both); err != nil {
		return err
	}
	if err := printJSON(s.State().Diff); err != nil {
		return err
	}
	if *apply {
		res, err := s.Save(context.Background())
		if err != nil {
			return err
		}
		return printJSON(res)
	}
	return nil
}

func cmdSave(args []string) error {
	fs := flag.NewFlagSet("save", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	var o openFlags
	o.bind(fs)
	file := fs.String("file", "", "config.bin to apply")
	legacy := fs.Bool("legacy", false, "use the legacy report-4 writer")
	yes := fs.Bool("yes", false, "confirm the write")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if !*yes {
		return fmt.Errorf("refusing to write without --yes (a backup is still taken)")
	}
	if *file == "" {
		return fmt.Errorf("--file is required")
	}
	raw, err := os.ReadFile(*file)
	if err != nil {
		return err
	}
	s, err := o.open()
	if err != nil {
		return err
	}
	defer s.Close()
	if err := s.LoadPending(raw); err != nil {
		return err
	}
	var res pedal.SaveResult
	if *legacy {
		res, err = s.SaveLegacy(context.Background())
	} else {
		res, err = s.Save(context.Background())
	}
	if err != nil {
		return err
	}
	return printJSON(res)
}

func cmdRaw(args []string) error {
	fs := flag.NewFlagSet("raw", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	var o openFlags
	o.bind(fs)
	report := fs.Int("report", 6, "report ID")
	payload := fs.String("payload", "", "payload bytes as hex")
	timeout := fs.Duration("reply-timeout", 750*time.Millisecond, "reply timeout")
	if err := fs.Parse(args); err != nil {
		return err
	}
	b, err := hex.DecodeString(strings.ReplaceAll(*payload, " ", ""))
	if err != nil {
		return err
	}
	s, err := o.open()
	if err != nil {
		return err
	}
	defer s.Close()
	r, err := s.RawCommand(byte(*report), b, *timeout)
	if err != nil {
		return err
	}
	fmt.Printf("% X\n", r)
	return nil
}

func cmdSniff(args []string) error {
	fs := flag.NewFlagSet("sniff", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	path := fs.String("path", "", "specific HID path (default: all SIMSONN interfaces)")
	seconds := fs.Float64("seconds", 5, "listen duration per interface")
	jsonl := fs.Bool("jsonl", false, "emit JSONL")
	if err := fs.Parse(args); err != nil {
		return err
	}
	return pedal.Sniff(*path, time.Duration(*seconds*float64(time.Second)), *jsonl, os.Stdout)
}

func cmdReplay(args []string) error {
	fs := flag.NewFlagSet("replay", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	file := fs.String("file", "", "trace.jsonl")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *file == "" {
		return fmt.Errorf("--file is required")
	}
	f, err := os.Open(*file)
	if err != nil {
		return err
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 0, 256*1024), 2*1024*1024)
	counts := map[string]int{}
	outFrames := 0
	for sc.Scan() {
		var rec pedal.TraceRecord
		if err := json.Unmarshal(sc.Bytes(), &rec); err != nil {
			continue
		}
		counts[rec.Dir+"/"+rec.Cmd]++
		if rec.Cmd == "read_output" && rec.Dir == "rx" {
			outFrames++
		}
	}
	if err := sc.Err(); err != nil {
		return err
	}
	return printJSON(map[string]any{"commands": counts, "outFrames": outFrames})
}

func parsePedal(s string) (pedal.Pedal, error) {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "throttle", "0", "t":
		return pedal.Throttle, nil
	case "brake", "1", "b":
		return pedal.Brake, nil
	case "clutch", "2", "c":
		return pedal.Clutch, nil
	default:
		return 0, fmt.Errorf("unknown pedal %q", s)
	}
}

func parsePoints(s string) ([]float64, error) {
	parts := strings.Split(s, ",")
	if len(parts) != pedal.CurvePoints {
		return nil, fmt.Errorf("need exactly %d comma-separated points", pedal.CurvePoints)
	}
	out := make([]float64, 0, len(parts))
	for _, p := range parts {
		v, err := strconv.ParseFloat(strings.TrimSpace(p), 64)
		if err != nil || v < 0 || v > 100 {
			return nil, fmt.Errorf("bad curve point %q (expected 0..100)", p)
		}
		out = append(out, v)
	}
	return out, nil
}

func printJSON(v any) error {
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	_, err = fmt.Fprintln(os.Stdout, string(b))
	return err
}
