package lab

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"
)

// A repo scan reads a Godot game's files without running it: its scenes
// as a tree (nodes, buttons, labels), its input actions and the values
// its scripts keep (var health). The Run form turns it into pick lists
// and a step tree, and the helper can write steps from it. It only
// reads: the clone is thrown away, nothing in it runs.

// RepoScan is what B.M.O found in a game's files.
type RepoScan struct {
	Repo      string      `json:"repo"`
	Ref       string      `json:"ref"`
	Path      string      `json:"path"`
	MainScene string      `json:"main_scene"`
	Scenes    []SceneInfo `json:"scenes"`
	Buttons   []ScanItem  `json:"buttons"` // click targets: name and text
	Actions   []string    `json:"actions"` // the game's input actions
	Texts     []string    `json:"texts"`   // label texts, for "see"
	Values    []string    `json:"values"`  // Node:property, for "check"
	Note      string      `json:"note,omitempty"`
	Scanned   time.Time   `json:"scanned"`
}

// SceneInfo is one .tscn file.
type SceneInfo struct {
	Path  string     `json:"path"` // res://...
	Main  bool       `json:"main"`
	Nodes []NodeInfo `json:"nodes"`
}

// NodeInfo is one node of a scene.
type NodeInfo struct {
	Path  string   `json:"path"` // Main/UI/Shop
	Name  string   `json:"name"`
	Type  string   `json:"type"`
	Depth int      `json:"depth"`
	Text  string   `json:"text,omitempty"`
	Props []string `json:"props,omitempty"` // script vars
	Scene string   `json:"scene,omitempty"` // an instanced scene
}

// ScanItem is a button.
type ScanItem struct {
	Name string `json:"name"`
	Text string `json:"text,omitempty"`
	Path string `json:"path"`
}

var (
	repoScanMu    sync.Mutex
	repoScanCache = map[string]RepoScan{}
)

// ScanRepo clones the game (shallow) and reads it. Results are kept ten
// minutes per repo, ref and folder.
func (m *Manager) ScanRepo(ctx context.Context, repo, ref, folder string) (RepoScan, error) {
	if repo == "" {
		repo, ref, folder = "", "", ""
	} else if err := m.CheckRepo(repo); err != nil {
		return RepoScan{}, err
	}
	if err := m.checkStart(StartRequest{Repo: repo, Ref: ref}); err != nil {
		return RepoScan{}, err
	}
	folder = strings.Trim(path.Clean("/"+folder), "/")
	key := repo + "\x00" + ref + "\x00" + folder
	repoScanMu.Lock()
	if c, ok := repoScanCache[key]; ok && time.Since(c.Scanned) < 10*time.Minute {
		repoScanMu.Unlock()
		return c, nil
	}
	repoScanMu.Unlock()
	var root string
	if repo == "" {
		root = m.cfg.DemoDir // the demo game, in the lab's image
		if root == "" {
			return RepoScan{}, fmt.Errorf("pick a repo first (no demo game folder here)")
		}
	} else {
		tmp, err := os.MkdirTemp(filepath.Join(m.cfg.DataDir, "runs"), "scan-")
		if err != nil {
			return RepoScan{}, err
		}
		defer os.RemoveAll(tmp)
		cctx, cancel := context.WithTimeout(ctx, 3*time.Minute)
		defer cancel()
		if err := m.clone(cctx, repo, ref, filepath.Join(tmp, "src")); err != nil {
			return RepoScan{}, err
		}
		root = filepath.Join(tmp, "src", filepath.FromSlash(folder))
	}
	s, err := scanGodot(root)
	if err != nil {
		return RepoScan{}, err
	}
	s.Repo, s.Ref, s.Path, s.Scanned = repo, ref, folder, time.Now()
	repoScanMu.Lock()
	if len(repoScanCache) > 50 {
		repoScanCache = map[string]RepoScan{}
	}
	repoScanCache[key] = s
	repoScanMu.Unlock()
	return s, nil
}

var (
	tscnHeader = regexp.MustCompile(`^\[(\w+)(.*)\]\s*$`)
	tscnAttr   = regexp.MustCompile(`(\w+)=("(?:[^"\\]|\\.)*"|\S+)`)
	extRef     = regexp.MustCompile(`ExtResource\(\s*"?([^")\s]+)"?\s*\)`)
	gdVar      = regexp.MustCompile(`^(?:@export(?:_\w+)?(?:\([^)]*\))?\s+)?var\s+([A-Za-z]\w*)`)
)

var buttonTypes = map[string]bool{"Button": true, "TextureButton": true, "CheckBox": true, "CheckButton": true, "LinkButton": true, "OptionButton": true, "MenuButton": true}

// scanGodot reads a Godot project folder.
func scanGodot(root string) (RepoScan, error) {
	out := RepoScan{Scenes: []SceneInfo{}, Buttons: []ScanItem{}, Actions: []string{}, Texts: []string{}, Values: []string{}}
	proj, err := os.ReadFile(filepath.Join(root, "project.godot"))
	if err != nil {
		return out, fmt.Errorf("no project.godot in that folder: pick the folder that has it")
	}
	section := ""
	for _, ln := range strings.Split(string(proj), "\n") {
		ln = strings.TrimSpace(ln)
		if strings.HasPrefix(ln, "[") {
			section = strings.Trim(ln, "[]")
			continue
		}
		if k, v, ok := strings.Cut(ln, "="); ok {
			k = strings.TrimSpace(k)
			if section == "application" && k == "run/main_scene" {
				out.MainScene = strings.Trim(strings.TrimSpace(v), `"`)
			}
			if section == "input" && k != "" && !strings.ContainsAny(k, " \t") {
				out.Actions = append(out.Actions, k)
			}
		}
	}
	scripts := map[string][]string{} // res path -> vars
	var scenes []string
	files := 0
	_ = filepath.WalkDir(root, func(p string, d os.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		name := d.Name()
		if d.IsDir() {
			if p != root && (strings.HasPrefix(name, ".") || name == "addons") {
				return filepath.SkipDir
			}
			return nil
		}
		if d.Type()&os.ModeSymlink != 0 || files > 2000 {
			return nil
		}
		rel, _ := filepath.Rel(root, p)
		res := "res://" + filepath.ToSlash(rel)
		switch filepath.Ext(name) {
		case ".tscn":
			files++
			scenes = append(scenes, res)
		case ".gd":
			files++
			scripts[res] = scriptVars(p)
		}
		return nil
	})
	sort.Strings(scenes)
	if len(scenes) > 300 {
		scenes, out.Note = scenes[:300], "only the first 300 scenes"
	}
	seenText, seenVal := map[string]bool{}, map[string]bool{}
	for _, res := range scenes {
		sc := readScene(filepath.Join(root, filepath.FromSlash(strings.TrimPrefix(res, "res://"))), scripts)
		sc.Path, sc.Main = res, res == out.MainScene
		for _, n := range sc.Nodes {
			if buttonTypes[n.Type] {
				out.Buttons = append(out.Buttons, ScanItem{Name: n.Name, Text: n.Text, Path: res + ":" + n.Path})
			} else if n.Text != "" && !seenText[n.Text] && len(out.Texts) < 200 {
				seenText[n.Text] = true
				out.Texts = append(out.Texts, n.Text)
			}
			for _, p := range n.Props {
				v := n.Name + ":" + p
				if !seenVal[v] && len(out.Values) < 300 {
					seenVal[v] = true
					out.Values = append(out.Values, v)
				}
			}
		}
		out.Scenes = append(out.Scenes, sc)
	}
	sort.SliceStable(out.Scenes, func(i, j int) bool { return out.Scenes[i].Main && !out.Scenes[j].Main })
	return out, nil
}

// readScene reads the node tree of a .tscn file.
func readScene(file string, scripts map[string][]string) SceneInfo {
	sc := SceneInfo{Nodes: []NodeInfo{}}
	f, err := os.Open(file)
	if err != nil {
		return sc
	}
	defer f.Close()
	ext := map[string]string{} // id -> res path
	var cur *NodeInfo
	flush := func() {
		if cur != nil && len(sc.Nodes) < 500 {
			sc.Nodes = append(sc.Nodes, *cur)
		}
		cur = nil
	}
	rootName := ""
	sn := bufio.NewScanner(f)
	sn.Buffer(make([]byte, 64<<10), 2<<20)
	for sn.Scan() {
		ln := strings.TrimSpace(sn.Text())
		if h := tscnHeader.FindStringSubmatch(ln); h != nil {
			flush()
			attrs := map[string]string{}
			for _, a := range tscnAttr.FindAllStringSubmatch(h[2], -1) {
				attrs[a[1]] = strings.Trim(a[2], `"`)
			}
			switch h[1] {
			case "ext_resource":
				ext[attrs["id"]] = attrs["path"]
			case "node":
				n := &NodeInfo{Name: attrs["name"], Type: attrs["type"]}
				parent, hasParent := attrs["parent"]
				switch {
				case !hasParent:
					rootName, n.Path = n.Name, n.Name
				case parent == ".":
					n.Path, n.Depth = rootName+"/"+n.Name, 1
				default:
					n.Path, n.Depth = rootName+"/"+parent+"/"+n.Name, strings.Count(parent, "/")+2
				}
				if m := extRef.FindStringSubmatch(h[2]); m != nil && strings.Contains(h[2], "instance=") {
					n.Scene = ext[m[1]]
					if n.Type == "" {
						n.Type = "scene"
					}
				}
				cur = n
			}
			continue
		}
		if cur == nil {
			continue
		}
		k, v, ok := strings.Cut(ln, "=")
		if !ok {
			continue
		}
		k, v = strings.TrimSpace(k), strings.TrimSpace(v)
		switch k {
		case "text":
			var t string
			if json.Unmarshal([]byte(v), &t) == nil {
				cur.Text = clip(oneLine(t, 80), 80)
			}
		case "script":
			if m := extRef.FindStringSubmatch(v); m != nil {
				cur.Props = scripts[ext[m[1]]]
			}
		}
	}
	flush()
	return sc
}

// scriptVars lists a script's top-level vars (not _private ones).
func scriptVars(file string) []string {
	b, err := os.ReadFile(file)
	if err != nil || len(b) > 1<<20 {
		return nil
	}
	var out []string
	for _, ln := range strings.Split(string(b), "\n") {
		if ln == "" || ln[0] == ' ' || ln[0] == '\t' {
			continue // only top-level
		}
		if m := gdVar.FindStringSubmatch(strings.TrimSpace(ln)); m != nil && !strings.HasPrefix(m[1], "_") && len(out) < 40 {
			out = append(out, m[1])
		}
	}
	return out
}

// scanMap is a repo scan in the shape the helper's checks read.
func (s RepoScan) scanMap() map[string]any {
	bs := []any{}
	for _, b := range s.Buttons {
		bs = append(bs, map[string]any{"name": b.Name, "text": b.Text, "path": b.Path})
	}
	return map[string]any{"buttons": bs, "actions": s.Actions, "values": s.Values, "texts": s.Texts, "main_scene": s.MainScene}
}

// RepoTodoHelp asks the helper model for to-do steps from a repo scan
// (the game isn't running yet, so no screenshot).
func (m *Manager) RepoTodoHelp(ctx context.Context, repo, ref, folder, goal, current string) (TodoHelp, error) {
	model := m.cfg.HelperModel
	if base, _ := m.cfg.chatURL(); model == "" || base == "" {
		return TodoHelp{}, fmt.Errorf("the to-do helper needs a chat model: set BMO_MODEL_URL (Argos's /v1) and BMO_HELPER_MODEL or BMO_REPORT_MODEL")
	}
	if len(goal) > 2000 || len(current) > 16<<10 {
		return TodoHelp{}, fmt.Errorf("goal or to-do list is too long")
	}
	s, err := m.ScanRepo(ctx, repo, ref, folder)
	if err != nil {
		return TodoHelp{}, err
	}
	if strings.TrimSpace(goal) == "" {
		goal = "a short test of the main things a player does from the first screen"
	}
	var b strings.Builder
	fmt.Fprintf(&b, "The developer wants to test: %s\n", goal)
	b.WriteString("The game isn't running; this is what B.M.O read from its files. The main scene starts first.\n")
	fmt.Fprintf(&b, "Main scene: %s\n", s.MainScene)
	for _, sc := range s.Scenes {
		fmt.Fprintf(&b, "Scene %s%s:\n", sc.Path, map[bool]string{true: " (main)"}[sc.Main])
		for _, n := range sc.Nodes {
			line := strings.Repeat("  ", n.Depth+1) + n.Name + " (" + n.Type + ")"
			if n.Text != "" {
				line += " text " + strconvQuote(n.Text)
			}
			if len(n.Props) > 0 {
				line += " vars " + strings.Join(n.Props, ", ")
			}
			b.WriteString(line + "\n")
		}
		if b.Len() > 12000 {
			break
		}
	}
	fmt.Fprintf(&b, "Input actions: %s\n", strings.Join(s.Actions, ", "))
	if strings.TrimSpace(current) != "" {
		fmt.Fprintf(&b, "The to-do list so far:\n%s\n", clip(current, 8000))
	}
	cctx, cancel := context.WithTimeout(ctx, 5*time.Minute)
	defer cancel()
	text, err := m.chat(cctx, model, fmt.Sprintf(todoHelpSystem, todoHelpList()), []any{map[string]any{"type": "text", "text": clip(b.String(), 16000)}})
	if err != nil {
		return TodoHelp{}, err
	}
	return parseHelper(text, s.scanMap(), model)
}

func strconvQuote(s string) string {
	b, _ := json.Marshal(s)
	return string(b)
}
