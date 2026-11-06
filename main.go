package main

import (
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"syscall"
	"time"
)

var credRegex = regexp.MustCompile(`://[^@/]+@`)

func sanitizeLog(s string) string {
	return credRegex.ReplaceAllString(s, "://***:***@")
}

type Config struct {
	RTSPURL         string  `json:"rtsp_url"`
	OutputDir       string  `json:"output_dir"`
	HLSOutputDir    string  `json:"hls_output_dir"`
	DiskLimitPct    float64 `json:"disk_limit_pct"`
	VideoDuration   string  `json:"video_duration"` // Used as segment time in seconds (e.g. "3600")
	CompressionDays float64 `json:"compression_days"`
	RetentionDays   float64 `json:"retention_days"`
	Port            string  `json:"port"`
	HWAccelDevice   string  `json:"hwaccel_device"`
}

type LogBuffer struct {
	mu    sync.Mutex
	lines []string
	limit int
}

func newLogBuffer(limit int) *LogBuffer {
	return &LogBuffer{limit: limit}
}

func (lb *LogBuffer) Write(p []byte) (n int, err error) {
	lb.mu.Lock()
	defer lb.mu.Unlock()
	clean := strings.ReplaceAll(string(p), "\r\n", "\n")
	clean = strings.ReplaceAll(clean, "\r", "\n")
	for _, l := range strings.Split(clean, "\n") {
		l = strings.TrimSpace(l)
		if l == "" {
			continue
		}
		// Ignore periodic progress stats (frame=, fps=, etc.)
		if strings.HasPrefix(l, "frame=") || (strings.Contains(l, "fps=") && strings.Contains(l, "time=")) {
			continue
		}
		// Ignore harmless RTSP audio timestamp jitter warnings
		if strings.Contains(l, "Queue input is backward in time") ||
			strings.Contains(l, "Non-monotonic DTS") ||
			strings.Contains(l, "incorrect timestamps in the output file") ||
			strings.Contains(l, "Last message repeated") {
			continue
		}
		if len(lb.lines) >= lb.limit {
			lb.lines = lb.lines[1:]
		}
		lb.lines = append(lb.lines, fmt.Sprintf("[%s] %s", time.Now().Format("2006-01-02 15:04:05"), sanitizeLog(l)))
	}
	return len(p), nil
}

func (lb *LogBuffer) GetLines() []string {
	lb.mu.Lock()
	defer lb.mu.Unlock()
	res := make([]string, len(lb.lines))
	copy(res, lb.lines)
	return res
}

var (
	config    Config
	startTime time.Time

	recMu           sync.Mutex
	recCmd          *exec.Cmd
	recRunning      bool
	recStartTime    time.Time
	recLastExitTime time.Time
	recLastExitErr  string
	recRestartCount int
	recLogs         = newLogBuffer(500)

	hlsMu      sync.Mutex
	hlsCmd     *exec.Cmd
	hlsLastReq time.Time
	hlsRunning bool
)

func main() {
	startTime = time.Now()

	dir, _ := os.UserConfigDir()
	path := filepath.Join(dir, "cam-recorder", "config.json")
	if err := loadConfig(path); err != nil {
		log.Fatalf("Failed to load config %s: %v", path, err)
	}

	os.MkdirAll(config.OutputDir, 0755)
	os.MkdirAll(config.HLSOutputDir, 0755)

	go recordContinuously()
	go runMaintenance()
	go manageHLSStream()

	http.HandleFunc("/", handleIndex)
	http.HandleFunc("/videos", handleVideos)
	http.HandleFunc("/hls/", handleHLS)
	http.HandleFunc("/api/keepalive", handleKeepalive)
	http.HandleFunc("/api/stats", handleStats)
	http.HandleFunc("/api/diagnostics", handleDiagnostics)
	http.HandleFunc("/api/recording/restart", handleRestartRecording)
	http.Handle("/download/", http.StripPrefix("/download/", http.FileServer(http.Dir(config.OutputDir))))

	log.Printf("Server listening on port %s", config.Port)
	log.Fatal(http.ListenAndServe(":"+config.Port, nil))
}

func loadConfig(path string) error {
	file, err := os.Open(path)
	if err != nil {
		return err
	}
	defer file.Close()
	return json.NewDecoder(file).Decode(&config)
}

func recordContinuously() {
	for {
		recMu.Lock()
		recRestartCount++
		recStartTime = time.Now()
		recRunning = true
		recLastExitErr = ""
		startMsg := fmt.Sprintf("Starting recording process (attempt #%d)...", recRestartCount)
		log.Println(startMsg)
		recLogs.Write([]byte(startMsg))

		cmd := exec.Command("ffmpeg",
			"-nostdin",
			"-hide_banner",
			"-loglevel", "error",
			"-nostats",
			"-hwaccel", "vaapi",
			"-hwaccel_device", config.HWAccelDevice,
			"-timeout", "10000000",
			"-use_wallclock_as_timestamps", "1",
			"-fflags", "+genpts",
			"-rtsp_transport", "tcp",
			"-i", config.RTSPURL,
			"-c:v", "copy",
			"-c:a", "aac",
			"-f", "segment",
			"-segment_time", config.VideoDuration,
			"-segment_atclocktime", "1",
			"-reset_timestamps", "1",
			"-strftime", "1",
			filepath.Join(config.OutputDir, "cam-%Y%m%d-%H%M%S.mp4"),
		)

		cmd.SysProcAttr = &syscall.SysProcAttr{Pdeathsig: syscall.SIGKILL} // no orphan ffmpeg if we die
		cmd.Stdout = os.Stdout
		cmd.Stderr = io.MultiWriter(os.Stderr, recLogs)
		recCmd = cmd
		recMu.Unlock()

		err := cmd.Run()

		recMu.Lock()
		recRunning = false
		recLastExitTime = time.Now()
		duration := time.Since(recStartTime).Round(time.Second)
		if err != nil {
			recLastExitErr = err.Error()
			errMsg := fmt.Sprintf("Recording ended after %v with error: %v", duration, err)
			log.Println(errMsg)
			recLogs.Write([]byte(errMsg))
		} else {
			okMsg := fmt.Sprintf("Recording ended normally after %v", duration)
			log.Println(okMsg)
			recLogs.Write([]byte(okMsg))
		}
		recCmd = nil
		recMu.Unlock()

		time.Sleep(5 * time.Second) // Wait before restarting
	}
}

func runMaintenance() {
	ticker := time.NewTicker(1 * time.Hour)
	for range ticker.C {
		log.Println("Running maintenance tasks...")
		compressOldFiles()
		deleteOldFiles()
		enforceDiskLimit()
	}
}

func compressOldFiles() {
	cutoff := time.Now().Add(-time.Duration(config.CompressionDays*24) * time.Hour)

	files, err := os.ReadDir(config.OutputDir)
	if err != nil {
		log.Printf("Error reading output dir: %v", err)
		return
	}

	for _, f := range files {
		if !strings.HasSuffix(f.Name(), ".mp4") || strings.Contains(f.Name(), "-hevc") {
			continue
		}

		info, err := f.Info()
		if err != nil {
			continue
		}

		if info.ModTime().Before(cutoff) {
			inputPath := filepath.Join(config.OutputDir, f.Name())
			outputPath := filepath.Join(config.OutputDir, strings.TrimSuffix(f.Name(), ".mp4")+"-hevc.mp4")

			log.Printf("Compressing %s to H.265 using VA-API...", f.Name())
			cmd := exec.Command("ffmpeg",
				"-hide_banner",
				"-loglevel", "error",
				"-nostats",
				"-hwaccel", "vaapi",
				"-hwaccel_device", config.HWAccelDevice,
				"-hwaccel_output_format", "vaapi",
				"-i", inputPath,
				"-c:v", "hevc_vaapi",
				"-c:a", "copy",
				outputPath,
			)

			if err := cmd.Run(); err == nil {
				os.Remove(inputPath)
				// Keep the "-hevc" name so the skip check above works, and keep the
				// original mtime so retention counts from recording time.
				os.Chtimes(outputPath, info.ModTime(), info.ModTime())
				log.Printf("Successfully compressed %s", f.Name())
			} else {
				log.Printf("Failed to compress %s: %v", f.Name(), err)
				os.Remove(outputPath) // Cleanup temp file
			}
		}
	}
}

func deleteOldFiles() {
	cutoff := time.Now().Add(-time.Duration(config.RetentionDays*24) * time.Hour)

	files, err := os.ReadDir(config.OutputDir)
	if err != nil {
		return
	}

	for _, f := range files {
		if !strings.HasSuffix(f.Name(), ".mp4") {
			continue
		}
		info, err := f.Info()
		if err == nil && info.ModTime().Before(cutoff) {
			path := filepath.Join(config.OutputDir, f.Name())
			os.Remove(path)
			log.Printf("Deleted old file: %s", path)
		}
	}
}

func enforceDiskLimit() {
	for {
		freePct := getFreeDiskPct(config.OutputDir)
		if freePct > config.DiskLimitPct {
			break
		}

		log.Printf("Disk free space (%.2f%%) <= %.2f%%, deleting oldest file...", freePct, config.DiskLimitPct)
		if !deleteOldestFile() {
			break
		}
	}
}

func deleteOldestFile() bool {
	files, err := os.ReadDir(config.OutputDir)
	if err != nil || len(files) == 0 {
		return false
	}

	type fileInfo struct {
		name string
		mod  time.Time
	}

	var list []fileInfo
	for _, f := range files {
		if !strings.HasSuffix(f.Name(), ".mp4") {
			continue
		}
		info, err := f.Info()
		if err == nil {
			list = append(list, fileInfo{f.Name(), info.ModTime()})
		}
	}

	if len(list) == 0 {
		return false
	}

	sort.Slice(list, func(i, j int) bool {
		return list[i].mod.Before(list[j].mod)
	})

	oldest := list[0].name
	os.Remove(filepath.Join(config.OutputDir, oldest))
	log.Printf("Deleted oldest file: %s", oldest)
	return true
}

func getFreeDiskPct(path string) float64 {
	var stat syscall.Statfs_t
	syscall.Statfs(path, &stat)
	total := stat.Blocks * uint64(stat.Bsize)
	free := stat.Bavail * uint64(stat.Bsize)
	if total == 0 {
		return 100.0
	}
	return float64(free) / float64(total) * 100.0
}

func manageHLSStream() {
	for {
		time.Sleep(5 * time.Second)
		hlsMu.Lock()
		if hlsRunning && time.Since(hlsLastReq) > 15*time.Second {
			log.Println("Stopping HLS stream (no active viewers)")
			if hlsCmd != nil && hlsCmd.Process != nil {
				hlsCmd.Process.Kill()
				hlsCmd.Wait()
			}
			hlsRunning = false

			// Cleanup old segments
			files, _ := filepath.Glob(filepath.Join(config.HLSOutputDir, "*"))
			for _, f := range files {
				os.Remove(f)
			}
		}
		hlsMu.Unlock()
	}
}

func handleKeepalive(w http.ResponseWriter, r *http.Request) {
	hlsMu.Lock()
	defer hlsMu.Unlock()

	hlsLastReq = time.Now()
	if !hlsRunning {
		log.Println("Starting HLS stream for viewers...")

		hlsPath := filepath.Join(config.HLSOutputDir, "stream.m3u8")
		hlsRTSP := strings.Replace(config.RTSPURL, "stream1", "stream2", 1)

		// Clean up any old segments before starting
		files, _ := filepath.Glob(filepath.Join(config.HLSOutputDir, "*"))
		for _, f := range files {
			os.Remove(f)
		}

		hlsCmd = exec.Command("ffmpeg",
			"-nostdin",
			"-hide_banner",
			"-loglevel", "error",
			"-nostats",
			"-hwaccel", "vaapi",
			"-hwaccel_device", config.HWAccelDevice,
			"-hwaccel_output_format", "vaapi",
			"-timeout", "10000000",
			"-use_wallclock_as_timestamps", "1",
			"-fflags", "+genpts",
			"-rtsp_transport", "tcp",
			"-i", hlsRTSP,
			"-c:v", "h264_vaapi",
			"-g", "15",
			"-b:v", "2M",
			"-c:a", "aac",
			"-f", "hls",
			"-hls_time", "1",
			"-hls_list_size", "3",
			"-hls_flags", "delete_segments",
			hlsPath,
		)

		hlsCmd.SysProcAttr = &syscall.SysProcAttr{Pdeathsig: syscall.SIGKILL}
		hlsCmd.Stdout = os.Stdout
		hlsCmd.Stderr = os.Stderr

		if err := hlsCmd.Start(); err != nil {
			log.Printf("Failed to start HLS: %v", err)
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		hlsRunning = true

		go func() {
			err := hlsCmd.Wait()
			log.Printf("HLS process exited: %v", err)
			hlsMu.Lock()
			hlsRunning = false
			hlsMu.Unlock()
		}()
	}

	w.WriteHeader(http.StatusOK)
}

func handleHLS(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-cache, no-store, must-revalidate")
	w.Header().Set("Pragma", "no-cache")
	w.Header().Set("Expires", "0")
	http.StripPrefix("/hls/", http.FileServer(http.Dir(config.HLSOutputDir))).ServeHTTP(w, r)
}

func handleIndex(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != "/" {
		http.NotFound(w, r)
		return
	}

	http.ServeFile(w, r, "index.html")
}

func handleVideos(w http.ResponseWriter, r *http.Request) {
	files, err := os.ReadDir(config.OutputDir)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}

	type vidInfo struct {
		Name string    `json:"name"`
		Size float64   `json:"size"`
		Mod  time.Time `json:"-"`
	}

	var list []vidInfo
	for _, f := range files {
		if !strings.HasSuffix(f.Name(), ".mp4") {
			continue
		}
		info, err := f.Info()
		if err == nil {
			list = append(list, vidInfo{
				Name: f.Name(),
				Size: float64(info.Size()) / 1024 / 1024,
				Mod:  info.ModTime(),
			})
		}
	}

	sort.Slice(list, func(i, j int) bool {
		return list[i].Name > list[j].Name
	})

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(list)
}

func getUsedSpaceGB(path string) float64 {
	var size int64
	files, err := os.ReadDir(path)
	if err != nil {
		return 0
	}
	for _, f := range files {
		if !strings.HasSuffix(f.Name(), ".mp4") {
			continue
		}
		info, err := f.Info()
		if err == nil {
			size += info.Size()
		}
	}
	return float64(size) / 1024 / 1024 / 1024
}

func handleStats(w http.ResponseWriter, r *http.Request) {
	stats := map[string]interface{}{
		"uptime":         time.Since(startTime).Round(time.Second).String(),
		"free_disk_pct":  getFreeDiskPct(config.OutputDir),
		"retention_days": config.RetentionDays,
		"used_space_gb":  getUsedSpaceGB(config.OutputDir),
	}
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(stats)
}

func checkCameraConnectivity(rtspURL string) (target string, reachable bool, errMsg string) {
	u, err := url.Parse(rtspURL)
	if err != nil {
		return "invalid url", false, err.Error()
	}
	host := u.Hostname()
	port := u.Port()
	if port == "" {
		port = "554"
	}
	target = net.JoinHostPort(host, port)
	conn, err := net.DialTimeout("tcp", target, 2*time.Second)
	if err != nil {
		return target, false, err.Error()
	}
	conn.Close()
	return target, true, ""
}

func handleDiagnostics(w http.ResponseWriter, r *http.Request) {
	targetHost, camReachable, camErr := checkCameraConnectivity(config.RTSPURL)

	recMu.Lock()
	recUptime := "0s"
	recPid := 0
	if recRunning && recCmd != nil && recCmd.Process != nil {
		recPid = recCmd.Process.Pid
		recUptime = time.Since(recStartTime).Round(time.Second).String()
	}
	recStatus := map[string]interface{}{
		"running":         recRunning,
		"pid":             recPid,
		"uptime":          recUptime,
		"restart_count":   recRestartCount,
		"last_start":      recStartTime.Format("2006-01-02 15:04:05"),
		"last_exit_time":  recLastExitTime.Format("2006-01-02 15:04:05"),
		"last_exit_error": recLastExitErr,
		"recent_logs":     recLogs.GetLines(),
	}
	recMu.Unlock()

	data := map[string]interface{}{
		"uptime":       time.Since(startTime).Round(time.Second).String(),
		"current_time": time.Now().Format("2006-01-02 15:04:05"),
		"camera": map[string]interface{}{
			"target":    targetHost,
			"reachable": camReachable,
			"error":     camErr,
		},
		"recording": recStatus,
		"storage": map[string]interface{}{
			"output_dir":    config.OutputDir,
			"free_disk_pct": getFreeDiskPct(config.OutputDir),
			"used_space_gb": getUsedSpaceGB(config.OutputDir),
		},
	}

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(data)
}

func handleRestartRecording(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}
	recMu.Lock()
	defer recMu.Unlock()

	if recCmd != nil && recCmd.Process != nil {
		log.Println("Manual restart requested from web UI")
		recLogs.Write([]byte("--- Manual restart requested from Web UI ---"))
		_ = recCmd.Process.Kill()
	}

	w.Header().Set("Content-Type", "application/json")
	w.Write([]byte(`{"status":"ok","message":"Recording process restarting"}`))
}
