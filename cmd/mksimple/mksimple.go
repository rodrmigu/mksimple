package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"html"
	"io"
	"log"
	"net/http"
	"os"
	"os/signal"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
	"unicode/utf8"

	"mksimple"
)

// Version can be overridden at build time via:
//   go build -ldflags="-X main.Version=0.1.0-alpha.1" ./cmd/mksimple
// When unset, it falls back to the root VERSION file embedded via version.go.
var Version = ""

func appVersion() string {
	if v := strings.TrimSpace(Version); v != "" {
		return v
	}
	if v := strings.TrimSpace(mksimple.Version); v != "" {
		return v
	}
	return "dev"
}

const (
	defaultDocsRoot      = "/opt/docs"
	defaultListenAddr    = ":8080"
	defaultConfigName    = "config.json"
	defaultMaxBodyChars  = 100_000
	defaultWatchInterval = 2 * time.Second
	defaultWatchDebounce = 1500 * time.Millisecond
)

var (
	defaultIgnoreDirs = []string{".git", "__pycache__", ".vscode", "node_modules"}
	defaultIgnoreFiles = []string{
		"index.html", "mksimple.py", "docs_manager.py",
		"catalog.json", "config.json", "search_index.json",
		"Caddyfile",
	}
	legacyIgnoreFiles = map[string]struct{}{
		"index_2.html": {}, "index_3.html": {}, "index_4.html": {}, "index_5.html": {},
		"index_6.html": {}, "index_7.html": {}, "index_8.html": {}, "index_9.html": {},
		"build_index.py": {}, "build_search_index.py": {},
		"docs_manager_2.py": {}, "docs_manager_3.py": {},
		"markdown-viewer.html": {}, "test_server.py": {},
	}
	specialExts = map[string]struct{}{
		".md": {}, ".mmd": {}, ".mermaid": {}, ".pdf": {}, ".html": {}, ".htm": {},
	}
	specialTextExts = map[string]struct{}{
		".md": {}, ".mmd": {}, ".mermaid": {}, ".html": {}, ".htm": {},
	}

	extKeyRe         = regexp.MustCompile(`^[a-z0-9_+-]+$`)
	mdHeadingRe      = regexp.MustCompile(`(?m)^#{1,3}\s+(.+)$`)
	mdNoiseRe        = regexp.MustCompile(`[#*` + "`" + `~>|]+`)
	mdLinkRe         = regexp.MustCompile(`\[([^\]]+)\]\([^)]+\)`)
	whitespaceRe     = regexp.MustCompile(`\s+`)
	htmlSkipBlockRe  = regexp.MustCompile(`(?is)<(script|style|noscript)\b[^>]*>.*?</(script|style|noscript)>`)
	htmlHeadingRe    = regexp.MustCompile(`(?is)<(?:title|h[1-3])\b[^>]*>(.*?)</(?:title|h[1-3])>`)
	htmlTagRe        = regexp.MustCompile(`<[^>]+>`)
)

type extConfig struct {
	Lang        string         `json:"lang"`
	Label       string         `json:"label"`
	Copy        string         `json:"copy"`
	NoHighlight bool           `json:"noHighlight,omitempty"`
	IndexText   *bool          `json:"indexText,omitempty"`
	Badge       map[string]any `json:"badge,omitempty"`
}

func defaultExtensions() map[string]any {
	return map[string]any{
		"sql":  extConfig{Lang: "sql", Label: "SQL Script", Copy: "Copy SQL"},
		"py":   extConfig{Lang: "python", Label: "Python Script", Copy: "Copy Python"},
		"sh":   extConfig{Lang: "bash", Label: "Shell Script", Copy: "Copy Shell"},
		"bash": extConfig{Lang: "bash", Label: "Shell Script", Copy: "Copy Shell"},
		"ksh":  extConfig{Lang: "bash", Label: "KornShell Script", Copy: "Copy Shell"},
		"rs":   extConfig{Lang: "rust", Label: "Rust Source", Copy: "Copy Rust"},
		"yaml": extConfig{Lang: "yaml", Label: "YAML File", Copy: "Copy YAML"},
		"yml":  extConfig{Lang: "yaml", Label: "YAML File", Copy: "Copy YAML"},
		"json": extConfig{Lang: "json", Label: "JSON File", Copy: "Copy JSON"},
		"ini":  extConfig{Lang: "ini", Label: "Config File", Copy: "Copy Config"},
		"conf": extConfig{Lang: "ini", Label: "Config File", Copy: "Copy Config"},
		"txt":  extConfig{Lang: "plaintext", Label: "Text File", Copy: "Copy Text", NoHighlight: true},
		"log":  extConfig{Lang: "plaintext", Label: "Log File", Copy: "Copy Log", NoHighlight: true},
	}
}

type runtimeRules struct {
	ignoreDirs  map[string]struct{}
	ignoreFiles map[string]struct{}
	allowedExts map[string]struct{}
	textExts    map[string]struct{}
}

type persistedConfig struct {
	Site        map[string]any
	Extensions  map[string]any
	IgnoreDirs  []string
	IgnoreFiles []string
	ExtraKeys   map[string]json.RawMessage
}

type searchDocument struct {
	ID       int    `json:"id"`
	Title    string `json:"title"`
	Filename string `json:"filename"`
	Path     string `json:"path"`
	Folder   string `json:"folder"`
	Type     string `json:"type"`
	Headings string `json:"headings"`
	Body     string `json:"body"`
}

type dirEntryJSON struct {
	Name  string `json:"name"`
	IsDir bool   `json:"is_dir"`
}

type fileSig struct {
	modTime int64
	size    int64
	exists  bool
}

func getFileSig(p string) fileSig {
	info, err := os.Stat(p)
	if err != nil {
		return fileSig{exists: false}
	}
	return fileSig{
		modTime: info.ModTime().UnixNano(),
		size:    info.Size(),
		exists:  true,
	}
}

func sanitizeExt(raw string) string {
	s := strings.ToLower(strings.TrimLeft(strings.TrimSpace(raw), "."))
	if s != "" && extKeyRe.MatchString(s) {
		return s
	}
	return ""
}

func loadConfig(configPath string, strictExisting bool) (persistedConfig, runtimeRules, error) {
	site := map[string]any{"title": "mksimple"}
	extensions := defaultExtensions()
	ignoreDirsList := append([]string(nil), defaultIgnoreDirs...)
	ignoreFilesList := append([]string(nil), defaultIgnoreFiles...)
	extraKeys := map[string]json.RawMessage{}

	data, readErr := os.ReadFile(configPath)
	if readErr != nil && !errors.Is(readErr, os.ErrNotExist) {
		if strictExisting {
			return persistedConfig{}, runtimeRules{}, fmt.Errorf("could not read existing %s: %w", configPath, readErr)
		}
		log.Printf("[WARN] Could not read %s, using defaults: %v", filepath.Base(configPath), readErr)
	}
	if readErr == nil && len(bytes.TrimSpace(data)) > 0 {
		var rawTop map[string]json.RawMessage
		if err := json.Unmarshal(data, &rawTop); err == nil && rawTop != nil {
			// Site
			if rawSite, ok := rawTop["site"]; ok {
				var userSite map[string]any
				if json.Unmarshal(rawSite, &userSite) == nil {
					for k, v := range userSite {
						site[k] = v
					}
				}
			}

			// Extensions
			if rawExts, ok := rawTop["extensions"]; ok {
				var userExts map[string]json.RawMessage
				if json.Unmarshal(rawExts, &userExts) == nil {
					for rawKey, rawVal := range userExts {
						ext := sanitizeExt(rawKey)
						if ext == "" {
							continue
						}
						trimmed := bytes.TrimSpace(rawVal)
						if bytes.Equal(trimmed, []byte("null")) || bytes.Equal(trimmed, []byte("false")) {
							extensions[ext] = false
							continue
						}
						var langStr string
						if json.Unmarshal(rawVal, &langStr) == nil {
							lang := strings.TrimSpace(langStr)
							if lang == "" {
								lang = "plaintext"
							}
							extensions[ext] = extConfig{
								Lang:        lang,
								Label:       strings.ToUpper(ext) + " File",
								Copy:        "Copy " + strings.ToUpper(ext),
								NoHighlight: lang == "plaintext",
							}
							continue
						}
						var obj map[string]any
						if json.Unmarshal(rawVal, &obj) == nil && obj != nil {
							merged := map[string]any{}
							if existing, ok := extensions[ext]; ok {
								if b, err := json.Marshal(existing); err == nil {
									_ = json.Unmarshal(b, &merged)
								}
							}
							for k, v := range obj {
								merged[k] = v
							}
							if _, ok := merged["lang"]; !ok {
								merged["lang"] = "plaintext"
							}
							if _, ok := merged["label"]; !ok {
								merged["label"] = strings.ToUpper(ext) + " File"
							}
							if _, ok := merged["copy"]; !ok {
								merged["copy"] = "Copy " + strings.ToUpper(ext)
							}
							extensions[ext] = merged
						}
					}
				}
			}

			// Ignore dirs
			if rawDirs, ok := rawTop["ignore_dirs"]; ok {
				var userDirs []string
				if json.Unmarshal(rawDirs, &userDirs) == nil {
					seen := make(map[string]struct{}, len(ignoreDirsList))
					for _, d := range ignoreDirsList {
						seen[d] = struct{}{}
					}
					for _, d := range userDirs {
						d = strings.TrimSpace(d)
						if d != "" {
							if _, exists := seen[d]; !exists {
								ignoreDirsList = append(ignoreDirsList, d)
								seen[d] = struct{}{}
							}
						}
					}
				}
			}

			// Ignore files
			if rawFiles, ok := rawTop["ignore_files"]; ok {
				var userFiles []string
				if json.Unmarshal(rawFiles, &userFiles) == nil {
					seen := make(map[string]struct{}, len(ignoreFilesList))
					for _, f := range ignoreFilesList {
						seen[f] = struct{}{}
					}
					for _, f := range userFiles {
						f = strings.TrimSpace(f)
						if f != "" {
							if _, exists := seen[f]; !exists {
								ignoreFilesList = append(ignoreFilesList, f)
								seen[f] = struct{}{}
							}
						}
					}
				}
			}

			// Preserve unknown top-level keys (excluding documents)
			for k, v := range rawTop {
				switch k {
				case "site", "extensions", "ignore_dirs", "ignore_files", "documents":
				default:
					extraKeys[k] = v
				}
			}
		} else {
			// Allow legacy top-level array (old search_index.json format),
			// but refuse to overwrite a broken/invalid config.json.
			var arr []any
			if arrErr := json.Unmarshal(data, &arr); arrErr != nil {
				if strictExisting {
					return persistedConfig{}, runtimeRules{}, fmt.Errorf(
						"invalid JSON in existing %s (%v); refusing to overwrite so your custom settings are preserved",
						configPath, err,
					)
				}
				log.Printf("[WARN] Could not parse %s, using defaults: %v", filepath.Base(configPath), err)
			}
		}
	}

	rules := runtimeRules{
		ignoreDirs:  make(map[string]struct{}, len(ignoreDirsList)),
		ignoreFiles: make(map[string]struct{}, len(ignoreFilesList)+len(legacyIgnoreFiles)+1),
		allowedExts: make(map[string]struct{}, len(specialExts)+len(extensions)),
		textExts:    make(map[string]struct{}, len(specialTextExts)+len(extensions)),
	}
	for _, d := range ignoreDirsList {
		rules.ignoreDirs[d] = struct{}{}
	}
	for _, f := range ignoreFilesList {
		rules.ignoreFiles[f] = struct{}{}
	}
	for f := range legacyIgnoreFiles {
		rules.ignoreFiles[f] = struct{}{}
	}
	rules.ignoreFiles[filepath.Base(configPath)] = struct{}{}

	for ext := range specialExts {
		rules.allowedExts[ext] = struct{}{}
	}
	for ext := range specialTextExts {
		rules.textExts[ext] = struct{}{}
	}

	for ext, val := range extensions {
		if b, ok := val.(bool); ok && !b {
			continue
		}
		if val == nil {
			continue
		}
		dotExt := "." + ext
		rules.allowedExts[dotExt] = struct{}{}

		indexText := true
		switch typed := val.(type) {
		case extConfig:
			if typed.IndexText != nil && !*typed.IndexText {
				indexText = false
			}
		case map[string]any:
			if v, ok := typed["indexText"].(bool); ok && !v {
				indexText = false
			}
		}
		if indexText {
			rules.textExts[dotExt] = struct{}{}
		}
	}

	return persistedConfig{
		Site:        site,
		Extensions:  extensions,
		IgnoreDirs:  ignoreDirsList,
		IgnoreFiles: ignoreFilesList,
		ExtraKeys:   extraKeys,
	}, rules, nil
}

func writeConfigAtomic(outputPath string, cfg persistedConfig, docs []searchDocument) error {
	var buf bytes.Buffer
	buf.WriteString("{\n")

	writeField := func(name string, val any) error {
		keyJSON, err := json.Marshal(name)
		if err != nil {
			return err
		}
		valJSON, err := json.MarshalIndent(val, "  ", "  ")
		if err != nil {
			return err
		}
		buf.WriteString("  ")
		buf.Write(keyJSON)
		buf.WriteString(": ")
		buf.Write(valJSON)
		buf.WriteString(",\n")
		return nil
	}

	if err := writeField("site", cfg.Site); err != nil {
		return err
	}
	if err := writeField("extensions", cfg.Extensions); err != nil {
		return err
	}
	if err := writeField("ignore_dirs", cfg.IgnoreDirs); err != nil {
		return err
	}
	if err := writeField("ignore_files", cfg.IgnoreFiles); err != nil {
		return err
	}

	if len(cfg.ExtraKeys) > 0 {
		extraNames := make([]string, 0, len(cfg.ExtraKeys))
		for k := range cfg.ExtraKeys {
			extraNames = append(extraNames, k)
		}
		sort.Strings(extraNames)
		for _, k := range extraNames {
			var decoded any
			if err := json.Unmarshal(cfg.ExtraKeys[k], &decoded); err != nil {
				continue
			}
			if err := writeField(k, decoded); err != nil {
				return err
			}
		}
	}

	if len(docs) == 0 {
		buf.WriteString("  \"documents\": []\n")
	} else {
		buf.WriteString("  \"documents\": [\n")
		for i, doc := range docs {
			docJSON, err := json.Marshal(doc)
			if err != nil {
				return err
			}
			buf.WriteString("    ")
			buf.Write(docJSON)
			if i < len(docs)-1 {
				buf.WriteByte(',')
			}
			buf.WriteByte('\n')
		}
		buf.WriteString("  ]\n")
	}
	buf.WriteString("}\n")

	tmpPath := outputPath + ".tmp"
	if err := os.WriteFile(tmpPath, buf.Bytes(), 0644); err != nil {
		return err
	}
	return os.Rename(tmpPath, outputPath)
}

func truncateUTF8(s string, maxChars int) string {
	if maxChars <= 0 || len(s) <= maxChars {
		return s
	}
	count := 0
	for i := range s {
		if count == maxChars {
			return s[:i]
		}
		count++
	}
	return s
}

func cleanMarkdown(raw string) string {
	s := mdNoiseRe.ReplaceAllString(raw, " ")
	s = mdLinkRe.ReplaceAllString(s, "$1")
	return strings.TrimSpace(whitespaceRe.ReplaceAllString(s, " "))
}

func extractMarkdownHeadings(raw string) []string {
	matches := mdHeadingRe.FindAllStringSubmatch(raw, -1)
	out := make([]string, 0, len(matches))
	for _, m := range matches {
		if len(m) > 1 {
			if h := strings.TrimSpace(m[1]); h != "" {
				out = append(out, h)
			}
		}
	}
	return out
}

func cleanHTML(raw string) string {
	s := htmlSkipBlockRe.ReplaceAllString(raw, " ")
	s = htmlTagRe.ReplaceAllString(s, " ")
	s = html.UnescapeString(s)
	return strings.TrimSpace(whitespaceRe.ReplaceAllString(s, " "))
}

func extractHTMLHeadings(raw string) []string {
	matches := htmlHeadingRe.FindAllStringSubmatch(raw, -1)
	out := make([]string, 0, len(matches))
	for _, m := range matches {
		if len(m) > 1 {
			h := htmlTagRe.ReplaceAllString(m[1], "")
			h = strings.TrimSpace(html.UnescapeString(h))
			if h != "" {
				out = append(out, h)
			}
		}
	}
	return out
}

func cleanPlainText(raw string) string {
	return strings.TrimSpace(whitespaceRe.ReplaceAllString(raw, " "))
}

func readFileText(p string, maxChars int) (string, error) {
	f, err := os.Open(p)
	if err != nil {
		return "", err
	}
	defer f.Close()

	// Read up to 4 bytes per rune to safely cover multi-byte UTF-8
	limit := int64(maxChars) * 4
	if limit <= 0 {
		limit = int64(defaultMaxBodyChars) * 4
	}
	data, err := io.ReadAll(io.LimitReader(f, limit))
	if err != nil {
		return "", err
	}
	if !utf8.Valid(data) {
		data = bytes.ToValidUTF8(data, []byte{})
	}
	return truncateUTF8(string(data), maxChars), nil
}

func buildIndex(rootDir, configPath string, maxChars int) (int, runtimeRules, error) {
	start := time.Now()
	initialSig := getFileSig(configPath)
	cfg, rules, err := loadConfig(configPath, true)
	if err != nil {
		return 0, rules, err
	}

	var docs []searchDocument
	docID := 0

	var walkDir func(currDir, relDir string) error
	walkDir = func(currDir, relDir string) error {
		entries, err := os.ReadDir(currDir)
		if err != nil {
			return err
		}
		sort.Slice(entries, func(i, j int) bool {
			return entries[i].Name() < entries[j].Name()
		})

		var subdirs []string
		for _, entry := range entries {
			name := entry.Name()
			if strings.HasPrefix(name, ".") {
				continue
			}
			fullPath := filepath.Join(currDir, name)
			if entry.IsDir() {
				if _, ignored := rules.ignoreDirs[name]; ignored {
					continue
				}
				subdirs = append(subdirs, name)
				continue
			}

			if _, ignored := rules.ignoreFiles[name]; ignored {
				continue
			}
			ext := strings.ToLower(filepath.Ext(name))
			if _, allowed := rules.allowedExts[ext]; !allowed {
				continue
			}

			relPath := name
			folderLabel := "Root"
			if relDir != "" {
				relPath = relDir + "/" + name
				folderLabel = relDir
			}
			title := strings.TrimSuffix(name, filepath.Ext(name))

			var body string
			var headings []string
			if _, isText := rules.textExts[ext]; isText {
				raw, readErr := readFileText(fullPath, maxChars)
				if readErr != nil {
					log.Printf("[WARN] Could not read %s: %v", relPath, readErr)
				} else {
					switch ext {
					case ".md":
						headings = extractMarkdownHeadings(raw)
						body = cleanMarkdown(raw)
					case ".html", ".htm":
						headings = extractHTMLHeadings(raw)
						body = cleanHTML(raw)
					default:
						body = cleanPlainText(raw)
					}
				}
			}

			docs = append(docs, searchDocument{
				ID:       docID,
				Title:    title,
				Filename: name,
				Path:     relPath,
				Folder:   folderLabel,
				Type:     strings.TrimPrefix(ext, "."),
				Headings: strings.Join(headings, " | "),
				Body:     body,
			})
			docID++
		}

		for _, sub := range subdirs {
			nextRel := sub
			if relDir != "" {
				nextRel = relDir + "/" + sub
			}
			if err := walkDir(filepath.Join(currDir, sub), nextRel); err != nil {
				log.Printf("[WARN] Skipping directory %s: %v", nextRel, err)
			}
		}
		return nil
	}

	if err := walkDir(rootDir, ""); err != nil {
		return 0, rules, err
	}

	// If config.json was edited while scanning, reload its config section before writing
	// so concurrent user edits (e.g., new extensions) are never clobbered.
	if getFileSig(configPath) != initialSig {
		reloadedCfg, reloadedRules, reloadErr := loadConfig(configPath, true)
		if reloadErr != nil {
			return 0, rules, reloadErr
		}
		cfg = reloadedCfg
		rules = reloadedRules
	}

	if err := writeConfigAtomic(configPath, cfg, docs); err != nil {
		return 0, rules, err
	}

	var sizeKB float64
	if st, err := os.Stat(configPath); err == nil {
		sizeKB = float64(st.Size()) / 1024.0
	}
	log.Printf("[INDEXER] Indexed %d files (%.1f KB) in %.1f ms -> %s",
		len(docs), sizeKB, float64(time.Since(start).Microseconds())/1000.0, filepath.Base(configPath))
	return len(docs), rules, nil
}

func getDirSnapshot(rootDir string, rules runtimeRules) map[string]fileSig {
	snap := make(map[string]fileSig)
	_ = filepath.WalkDir(rootDir, func(p string, d os.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if p == rootDir {
			return nil
		}
		name := d.Name()
		if strings.HasPrefix(name, ".") {
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		if d.IsDir() {
			if _, ignored := rules.ignoreDirs[name]; ignored {
				return filepath.SkipDir
			}
			return nil
		}
		if _, ignored := rules.ignoreFiles[name]; ignored {
			return nil
		}
		ext := strings.ToLower(filepath.Ext(name))
		if _, allowed := rules.allowedExts[ext]; !allowed {
			return nil
		}
		if info, statErr := d.Info(); statErr == nil {
			snap[p] = fileSig{modTime: info.ModTime().UnixNano(), size: info.Size(), exists: true}
		}
		return nil
	})
	return snap
}

func snapshotsEqual(a, b map[string]fileSig) bool {
	if len(a) != len(b) {
		return false
	}
	for k, va := range a {
		if vb, ok := b[k]; !ok || va != vb {
			return false
		}
	}
	return true
}

func watchIndex(ctx context.Context, rootDir, configPath string, interval, debounce time.Duration, maxChars int) {
	log.Printf("[WATCHER] Monitoring %s (poll=%s, debounce=%s)...", rootDir, interval, debounce)
	_, rules, err := buildIndex(rootDir, configPath, maxChars)
	if err != nil {
		log.Printf("[WARN] Initial index build failed: %v", err)
		_, rules, _ = loadConfig(configPath, false)
	}
	lastConfigSig := getFileSig(configPath)
	lastSnap := getDirSnapshot(rootDir, rules)
	var pendingSince time.Time

	ticker := time.NewTicker(interval)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			currConfigSig := getFileSig(configPath)
			if currConfigSig != lastConfigSig {
				_, rules, _ = loadConfig(configPath, false)
				lastConfigSig = currConfigSig
				lastSnap = getDirSnapshot(rootDir, rules)
				pendingSince = time.Now()
			}

			currSnap := getDirSnapshot(rootDir, rules)
			if !snapshotsEqual(currSnap, lastSnap) {
				lastSnap = currSnap
				pendingSince = time.Now()
			}

			if !pendingSince.IsZero() && time.Since(pendingSince) >= debounce {
				_, newRules, buildErr := buildIndex(rootDir, configPath, maxChars)
				if buildErr != nil {
					log.Printf("[WARN] Index rebuild failed: %v", buildErr)
				} else {
					rules = newRules
				}
				lastConfigSig = getFileSig(configPath)
				lastSnap = getDirSnapshot(rootDir, rules)
				pendingSince = time.Time{}
			}
		}
	}
}

type rulesCache struct {
	mu         sync.Mutex
	configPath string
	sig        fileSig
	rules      runtimeRules
	loaded     bool
}

func (rc *rulesCache) get() runtimeRules {
	rc.mu.Lock()
	defer rc.mu.Unlock()
	sig := getFileSig(rc.configPath)
	if !rc.loaded || sig != rc.sig {
		_, rc.rules, _ = loadConfig(rc.configPath, false)
		rc.sig = sig
		rc.loaded = true
	}
	return rc.rules
}

type server struct {
	docsRoot   string
	webIndex   string
	configPath string
	rules      *rulesCache
}

func (s *server) resolveSafePath(urlPath string) (string, bool) {
	if strings.ContainsRune(urlPath, 0) {
		return "", false
	}
	cleanedURL := path.Clean("/" + urlPath)
	relOS := filepath.FromSlash(strings.TrimPrefix(cleanedURL, "/"))
	target := filepath.Clean(filepath.Join(s.docsRoot, relOS))

	rel, err := filepath.Rel(s.docsRoot, target)
	if err != nil {
		return "", false
	}
	if rel == ".." || strings.HasPrefix(rel, ".."+string(os.PathSeparator)) {
		return "", false
	}
	return target, true
}

func (s *server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Add("Vary", "Accept")
	w.Header().Set("X-MkSimple-Version", appVersion())

	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		http.Error(w, "Method Not Allowed", http.StatusMethodNotAllowed)
		return
	}

	wantsJSON := strings.Contains(r.Header.Get("Accept"), "application/json")
	cleanURL := path.Clean("/" + r.URL.Path)

	// Root / SPA fallback when Accept does not request JSON
	if cleanURL == "/" && !wantsJSON {
		s.serveWebIndex(w, r)
		return
	}

	target, ok := s.resolveSafePath(r.URL.Path)
	if !ok {
		http.Error(w, "Forbidden", http.StatusForbidden)
		return
	}

	info, err := os.Stat(target)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			http.NotFound(w, r)
			return
		}
		http.Error(w, "Internal Server Error", http.StatusInternalServerError)
		return
	}

	if info.IsDir() {
		if wantsJSON {
			s.serveJSONDir(w, r, target)
			return
		}
		// Serve index.html inside subdirectories if present, otherwise 404
		subIndex := filepath.Join(target, "index.html")
		if st, err := os.Stat(subIndex); err == nil && !st.IsDir() {
			s.serveStaticFile(w, r, subIndex, false)
			return
		}
		http.NotFound(w, r)
		return
	}

	noCache := filepath.Clean(target) == filepath.Clean(s.configPath)
	s.serveStaticFile(w, r, target, noCache)
}

func (s *server) serveWebIndex(w http.ResponseWriter, r *http.Request) {
	if s.webIndex == "" {
		http.Error(w, "index.html not configured", http.StatusInternalServerError)
		return
	}
	if st, err := os.Stat(s.webIndex); err == nil && !st.IsDir() {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Cache-Control", "no-cache")
		http.ServeFile(w, r, s.webIndex)
		return
	}
	http.Error(w, "index.html not found", http.StatusNotFound)
}

func (s *server) serveJSONDir(w http.ResponseWriter, r *http.Request, dirPath string) {
	dirEntries, err := os.ReadDir(dirPath)
	if err != nil {
		http.Error(w, "Forbidden", http.StatusForbidden)
		return
	}

	rules := s.rules.get()
	entries := make([]dirEntryJSON, 0, len(dirEntries))
	for _, entry := range dirEntries {
		name := entry.Name()
		if strings.HasPrefix(name, ".") {
			continue
		}
		isDir := entry.IsDir()
		if isDir {
			if _, ignored := rules.ignoreDirs[name]; ignored {
				continue
			}
		} else {
			if _, ignored := rules.ignoreFiles[name]; ignored {
				continue
			}
		}
		entries = append(entries, dirEntryJSON{
			Name:  name,
			IsDir: isDir,
		})
	}

	sort.Slice(entries, func(i, j int) bool {
		return strings.ToLower(entries[i].Name) < strings.ToLower(entries[j].Name)
	})

	payload, err := json.Marshal(entries)
	if err != nil {
		http.Error(w, "Internal Server Error", http.StatusInternalServerError)
		return
	}

	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Content-Length", strconv.Itoa(len(payload)))
	w.WriteHeader(http.StatusOK)
	if r.Method != http.MethodHead {
		_, _ = w.Write(payload)
	}
}

func (s *server) serveStaticFile(w http.ResponseWriter, r *http.Request, filePath string, noCache bool) {
	f, err := os.Open(filePath)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	defer f.Close()

	info, err := f.Stat()
	if err != nil || info.IsDir() {
		http.NotFound(w, r)
		return
	}

	if noCache {
		w.Header().Set("Cache-Control", "no-cache")
		if strings.EqualFold(filepath.Ext(filePath), ".json") {
			w.Header().Set("Content-Type", "application/json; charset=utf-8")
		}
	}

	http.ServeContent(w, r, info.Name(), info.ModTime(), f)
}

func envOrDefault(key, fallback string) string {
	if val := strings.TrimSpace(os.Getenv(key)); val != "" {
		return val
	}
	return fallback
}

func envBoolOrDefault(key string, fallback bool) bool {
	val := strings.TrimSpace(strings.ToLower(os.Getenv(key)))
	if val == "" {
		return fallback
	}
	return val == "1" || val == "true" || val == "yes" || val == "on"
}

func resolveWebIndex(absRoot, explicitWeb string) (string, error) {
	webOverride := strings.TrimSpace(explicitWeb)
	if webOverride == "" {
		webOverride = strings.TrimSpace(os.Getenv("WEB_INDEX"))
	}
	if webOverride != "" {
		absWeb, err := filepath.Abs(webOverride)
		if err != nil {
			return "", fmt.Errorf("invalid web UI path %q: %w", webOverride, err)
		}
		if st, err := os.Stat(absWeb); err != nil || st.IsDir() {
			return "", fmt.Errorf("web UI file not found: %s", absWeb)
		}
		return absWeb, nil
	}

	localIndex := filepath.Join(absRoot, "index.html")
	if st, err := os.Stat(localIndex); err != nil || st.IsDir() {
		return "", fmt.Errorf(
			"mandatory index.html not found in docs directory: %s (copy web/index.html into %s or specify -web <path>)",
			localIndex, absRoot,
		)
	}
	return localIndex, nil
}

func main() {
	var docsDir string
	var dirFlagSet bool
	setDir := func(v string) error {
		docsDir = v
		dirFlagSet = true
		return nil
	}

	var buildOnly bool
	var watchOnly bool
	var serveMode bool
	var showVersion bool
	var outputPath string

	flag.BoolVar(&showVersion, "v", false, "Print mksimple version and exit (shorthand for -version)")
	flag.BoolVar(&showVersion, "version", false, "Print mksimple version and exit")
	flag.Func("d", "Root directory containing documentation files (shorthand for -dir/-root)", setDir)
	flag.Func("dir", "Root directory containing documentation files (default: DOCS_ROOT or /opt/docs)", setDir)
	flag.Func("root", "Root directory containing documentation files (alias for -dir)", setDir)
	flag.BoolVar(&buildOnly, "b", false, "Build config.json once and exit without starting the HTTP server (shorthand for -build)")
	flag.BoolVar(&buildOnly, "build", false, "Build config.json once and exit without starting the HTTP server")
	flag.BoolVar(&watchOnly, "w", false, "Watch directory and update config.json without starting the HTTP server (shorthand for -watch)")
	flag.BoolVar(&watchOnly, "watch", false, "Watch directory and update config.json without starting the HTTP server")
	flag.BoolVar(&serveMode, "s", false, "Run the HTTP server + background watcher (default mode; shorthand for -serve)")
	flag.BoolVar(&serveMode, "serve", false, "Run the HTTP server + background watcher (default mode)")
	flag.StringVar(&outputPath, "o", "", "Output config/index JSON file path (shorthand for -output, default: <dir>/config.json)")
	flag.StringVar(&outputPath, "output", "", "Output config/index JSON file path (default: <dir>/config.json)")
	webFlag := flag.String("web", "", "Path to index.html (default: WEB_INDEX env var or mandatory <dir>/index.html)")
	listenFlag := flag.String("listen", envOrDefault("LISTEN_ADDR", defaultListenAddr), "HTTP listen address")
	indexFlag := flag.Bool("index", envBoolOrDefault("ENABLE_INDEX", true), "Run built-in background indexer alongside the HTTP server (set -index=false or ENABLE_INDEX=false for read-only docs)")
	intervalFlag := flag.Duration("index-interval", defaultWatchInterval, "Polling interval for built-in indexer")
	debounceFlag := flag.Duration("index-debounce", defaultWatchDebounce, "Debounce delay for built-in indexer")
	maxCharsFlag := flag.Int("max-chars", defaultMaxBodyChars, "Maximum characters indexed per file")
	flag.Usage = func() {
		fmt.Fprintf(flag.CommandLine.Output(), "Usage: mksimple [flags] [directory]\n\nFlags:\n")
		flag.PrintDefaults()
	}
	flag.Parse()

	if showVersion {
		fmt.Printf("mksimple v%s\n", appVersion())
		return
	}

	modeCount := 0
	if buildOnly {
		modeCount++
	}
	if watchOnly {
		modeCount++
	}
	if serveMode {
		modeCount++
	}
	if modeCount > 1 {
		log.Fatalf("Cannot combine -build, -watch, and -serve")
	}

	if !dirFlagSet {
		if flag.NArg() > 0 {
			docsDir = flag.Arg(0)
		} else {
			docsDir = envOrDefault("DOCS_ROOT", defaultDocsRoot)
		}
	}

	absRoot, err := filepath.Abs(docsDir)
	if err != nil {
		log.Fatalf("Invalid root path %q: %v", docsDir, err)
	}
	if st, err := os.Stat(absRoot); err != nil || !st.IsDir() {
		log.Fatalf("Root directory not found: %s", absRoot)
	}

	configPath := filepath.Join(absRoot, defaultConfigName)
	if strings.TrimSpace(outputPath) != "" {
		configPath, err = filepath.Abs(outputPath)
		if err != nil {
			log.Fatalf("Invalid output path %q: %v", outputPath, err)
		}
	}

	if buildOnly {
		if _, _, err := buildIndex(absRoot, configPath, *maxCharsFlag); err != nil {
			log.Fatalf("Index build failed: %v", err)
		}
		return
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	if watchOnly {
		watchIndex(ctx, absRoot, configPath, *intervalFlag, *debounceFlag, *maxCharsFlag)
		fmt.Println("mksimple watcher stopped.")
		return
	}

	webIndexPath, err := resolveWebIndex(absRoot, *webFlag)
	if err != nil {
		log.Fatalf("[ERROR] %v", err)
	}

	if *indexFlag {
		go watchIndex(ctx, absRoot, configPath, *intervalFlag, *debounceFlag, *maxCharsFlag)
	}

	srv := &server{
		docsRoot:   absRoot,
		webIndex:   webIndexPath,
		configPath: configPath,
		rules:      &rulesCache{configPath: configPath},
	}

	httpServer := &http.Server{
		Addr:              *listenFlag,
		Handler:           srv,
		ReadHeaderTimeout: 10 * time.Second,
	}

	go func() {
		<-ctx.Done()
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = httpServer.Shutdown(shutdownCtx)
	}()

	log.Printf("[SERVER] mksimple v%s listening on %s (root=%s, web=%s, index=%v)",
		appVersion(), *listenFlag, absRoot, webIndexPath, *indexFlag)
	if err := httpServer.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
		log.Fatalf("Server error: %v", err)
	}
	fmt.Println("mksimple stopped.")
}
