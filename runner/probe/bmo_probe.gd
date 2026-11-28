extends Node
## B.M.O probe: added as an autoload to the run's copy of the project.
## Twice a second it appends one JSON line of engine numbers to the file
## named by BMO_PERF_FILE, which the runner reads for the dashboard.
## It does nothing in headless runs (imports and scene edits).

var _file: FileAccess
var _start_ms := 0
var _acc := 0.0


func _ready() -> void:
	process_mode = Node.PROCESS_MODE_ALWAYS
	var path := OS.get_environment("BMO_PERF_FILE")
	if path == "" or DisplayServer.get_name() == "headless":
		set_process(false)
		return
	_file = FileAccess.open(path, FileAccess.READ_WRITE if FileAccess.file_exists(path) else FileAccess.WRITE)
	if _file == null:
		push_warning("BMO probe: cannot open %s" % path)
		set_process(false)
		return
	_file.seek_end()
	_start_ms = Time.get_ticks_msec()


func _process(delta: float) -> void:
	_acc += delta
	if _acc < 0.5:
		return
	_acc = 0.0
	var row := {
		"t": (Time.get_ticks_msec() - _start_ms) / 1000.0,
		"fps": Performance.get_monitor(Performance.TIME_FPS),
		"process_ms": Performance.get_monitor(Performance.TIME_PROCESS) * 1000.0,
		"physics_ms": Performance.get_monitor(Performance.TIME_PHYSICS_PROCESS) * 1000.0,
		"draw_calls": Performance.get_monitor(Performance.RENDER_TOTAL_DRAW_CALLS_IN_FRAME),
		"objects": Performance.get_monitor(Performance.RENDER_TOTAL_OBJECTS_IN_FRAME),
		"nodes": Performance.get_monitor(Performance.OBJECT_NODE_COUNT),
		"mem_mb": Performance.get_monitor(Performance.MEMORY_STATIC) / 1048576.0,
		"vram_mb": Performance.get_monitor(Performance.RENDER_VIDEO_MEM_USED) / 1048576.0,
	}
	_file.store_line(JSON.stringify(row))
	_file.flush()
