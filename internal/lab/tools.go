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

projectPath is always the run's project, so leave it out. Every runtime tool takes an optional run_id; without it the call goes to your current run.

Resources: a run starts like a typical player's PC (6 cores, 16 GB) on the CPU. It grows while it is pegged, up to a hard cap (10 cores, 32 GB), and shrinks again when it calms down. A run that stays maxed out at the cap on the CPU moves to the GPU by itself, back at 6 cores and 16 GB (the game restarts: call run_project again). bmo_run_report shows the limits and use. For a game that is too heavy or badly optimized even then, bmo_compute is overdrive. Frame rates on the CPU come from software rendering and are much lower than on a real graphics card.`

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
				"gpu":   map[string]any{"type": "string", "enum": []string{"", "cpu", "gpu"}, "description": "Leave empty to start on the CPU and move to the GPU only if the game maxes out the CPU. \"cpu\" never uses the GPU. \"gpu\" starts on the lab's GPU (for real frame rates), when the lab has one and it is free."},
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
			Description: "Summary of a run: state, errors and warnings with their log lines, frame rate (average, lowest, slowest process time), and the tool calls made so far.",
			InputSchema: obj(map[string]any{"run_id": runIDProp}),
		},
		{
			Name: "bmo_compute",
			Description: "BMO's compute skill: overdrive for a game that is too heavy or badly optimized for a typical player's PC. Gives the run more cores and memory than the normal cap and the lab's GPU (moving it there if needed; the game restarts, so call run_project again). " +
				"Use it after bmo_run_report shows the run maxed out at the normal cap and you still need to test it. One run at a time. off: true goes back to the normal limits.",
			InputSchema: obj(map[string]any{
				"run_id": runIDProp,
				"off":    map[string]any{"type": "boolean", "description": "Leave overdrive and go back to the normal limits."},
				"reason": str("Why the game needs it, e.g. 'pathfinding spikes to 12 cores'. Shown on the dashboard."),
			}),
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
