package lab

import (
	_ "embed"
	"encoding/json"

	"github.com/wizard815/bmo/internal/mcp"
	"github.com/wizard815/bmo/internal/runner"
)

// runtime_tools.json is the tool list of Godot MCP Runtime 4.0.1, so agents
// see the full set before the first run. A live run's list replaces it.
//
//go:embed runtime_tools.json
var runtimeToolsJSON []byte

func defaultTools() []mcp.Tool {
	var t []mcp.Tool
	_ = json.Unmarshal(runtimeToolsJSON, &t)
	return t
}

// Instructions are sent to every MCP client on initialize.
const Instructions = `B.M.O is a shared Godot test lab. Each test happens in a throwaway run: a fresh container with Godot, a virtual screen and Godot MCP Runtime. People watch runs live on the Godot Dashboard.

Workflow:
1. bmo_start_run with repo (https git URL) and ref, or no repo for the built-in demo game. It waits until the run is ready and becomes your current run.
2. run_project (add profiling: true to measure), then take_screenshot, get_ui_elements, simulate_input, run_script, get_debug_output, profile_project. Headless editing tools (create_scene, add_node, validate, ...) work too and change only the run's copy of the project.
3. bmo_run_report for errors, frame rate and steps; bmo_stop_run when done. Idle runs end by themselves.

projectPath is always the run's project, so leave it out. Every runtime tool takes an optional run_id; without it the call goes to your current run. Frame rates come from software rendering unless the run was started with gpu: "nvidia". To test a weaker machine, start the run with profile (laptop, low-end, potato) or cpus and memory_mb, and fps_cap to lock the frame rate. Runs are capped at the lab's default frame rate (usually 60) unless you pass fps_cap: -1. The lab shares the server with other work: if a start is refused because the server is busy or the lab's CPU budget is used up, pick a smaller profile, stop a finished run, or try again later.`

func obj(props map[string]any, required ...string) json.RawMessage {
	s := map[string]any{"type": "object", "properties": props}
	if len(required) > 0 {
		s["required"] = required
	}
	b, _ := json.Marshal(s)
	return b
}

func str(desc string) map[string]any { return map[string]any{"type": "string", "description": desc} }

var runIDProp = str("Run to act on. Leave out to use your current run.")

// LabTools are B.M.O's own tools.
func LabTools() []mcp.Tool {
	return []mcp.Tool{
		{
			Name: "bmo_start_run",
			Description: "Start a throwaway test run and make it your current run. Clones repo at ref into a fresh container, imports it, starts Godot MCP Runtime, and waits (up to about 45 s) until it is ready. " +
				"Leave repo out to test the built-in demo game. Returns the run id, its state and its dashboard link. If it is still importing when this returns, the next tool call waits for it.",
			InputSchema: obj(map[string]any{
				"repo":  str("Git URL over https, e.g. https://github.com/you/game or a Forgejo URL. Leave out for the demo game."),
				"ref":   str("Branch, tag or commit to test. Default: the repo's default branch."),
				"path":  str("Folder inside the repo that holds project.godot, when it is not at the top."),
				"label": str("Short name shown on the dashboard, e.g. 'jump fix check'."),
				"gpu":   map[string]any{"type": "string", "enum": []string{"", "nvidia"}, "description": "Leave empty for CPU rendering (fine for checking behaviour). \"nvidia\" renders on the NVIDIA P4 for real frame rates, when the lab has it turned on."},
				"profile": map[string]any{"type": "string", "enum": []string{"server", "desktop", "laptop", "low-end", "potato"},
					"description": "Hardware limit, to see how the game copes on a weaker machine: server (default), desktop (4 cores, 8 GB), laptop (2 cores, 4 GB), low-end (1 core, 2 GB), potato (half a core, 1 GB). Limits CPU time and memory; it does not slow the graphics card."},
				"cpus":      map[string]any{"type": "number", "description": "Exact CPU cores instead of a profile, e.g. 1.5."},
				"memory_mb": map[string]any{"type": "integer", "description": "Exact memory limit in MB instead of a profile. The game is killed if it goes over."},
				"fps_cap":   map[string]any{"type": "integer", "description": "Cap the game's frame rate (Godot's max_fps), e.g. 30. Leave out for the lab's default cap (usually 60, to save power); -1 for no cap, when you need the top frame rate."},
			}),
		},
		{
			Name:        "bmo_list_runs",
			Description: "List recent runs, newest first: id, label, state, who started it, errors, average and lowest frame rate.",
			InputSchema: obj(map[string]any{"active": map[string]any{"type": "boolean", "description": "Only runs that are still live."}}),
		},
		{
			Name:        "bmo_use_run",
			Description: "Make another live run your current run, e.g. one a person started from the dashboard.",
			InputSchema: obj(map[string]any{"run_id": str("The run to use.")}, "run_id"),
		},
		{
			Name:        "bmo_run_report",
			Description: "Summary of a run: state, hardware limits, CPU cores and memory used (average and peak), errors and warnings with their log lines, frame rate (average, lowest, slowest process time), and the tool calls made so far.",
			InputSchema: obj(map[string]any{"run_id": runIDProp}),
		},
		{
			Name:        "bmo_stop_run",
			Description: "End a run now and delete its container. Logs, frame-rate samples, steps and screenshots stay on the dashboard.",
			InputSchema: obj(map[string]any{"run_id": runIDProp}),
		},
	}
}

// PassThrough rewrites a runtime tool for agents: projectPath is removed
// (the run picks it) and run_id is added.
func PassThrough(t mcp.Tool) mcp.Tool {
	var schema map[string]any
	if json.Unmarshal(t.InputSchema, &schema) != nil || schema == nil {
		schema = map[string]any{"type": "object"}
	}
	props, _ := schema["properties"].(map[string]any)
	if props == nil {
		props = map[string]any{}
	}
	delete(props, "projectPath")
	props["run_id"] = runIDProp
	schema["properties"] = props
	if req, ok := schema["required"].([]any); ok {
		out := []any{}
		for _, r := range req {
			if r != "projectPath" {
				out = append(out, r)
			}
		}
		if len(out) == 0 {
			delete(schema, "required")
		} else {
			schema["required"] = out
		}
	}
	b, _ := json.Marshal(schema)
	t.InputSchema = b
	return t
}

// AgentTools is everything tools/list offers.
func AgentTools(runtime []mcp.Tool) []mcp.Tool {
	out := LabTools()
	for _, t := range runtime {
		if _, blocked := runner.Blocked[t.Name]; blocked {
			continue
		}
		out = append(out, PassThrough(t))
	}
	return out
}
