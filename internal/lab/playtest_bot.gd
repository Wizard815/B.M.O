extends RefCounted
## B.M.O playtest bot, sent to the game with run_script. B.M.O fills in JOB,
## CONFIG (JSON) and SOURCE (a playtest script) before sending it.
## Jobs: scan (what's on screen, plus deep checks), click (press one button
## like a player would), move (can the player move each way), mash (random
## buttons for a while, watching the player), replay (play back a recorded
## trace, watching the same way), user (run a playtest script), and vstart,
## vstep, vstop (lockstep play for a game-playing model, see vision.go).
## The checks while mashing borrow ideas from MIT-licensed projects:
## playtest-agent (soft lock, teleport, clip-through, resources never
## negative) and godot-playtest (replaying a verified session as a test).

const JOB := __JOB__
const CONFIG_JSON := __CONFIG__
const SOURCE := __SOURCE__


func execute(scene_tree: SceneTree) -> Variant:
	var cfg = JSON.parse_string(CONFIG_JSON)
	if typeof(cfg) != TYPE_DICTIONARY:
		cfg = {}
	var bot := Bot.new(scene_tree, cfg)
	var out := {}
	match JOB:
		"scan":
			out = await bot.scan()
		"click":
			out = await bot.click_check(str(cfg.get("button", "")))
		"move":
			out = await bot.move_test()
		"mash":
			out = await bot.mash(float(cfg.get("seconds", 10)))
		"replay":
			out = await bot.replay(cfg.get("trace", []))
		"user":
			out = await bot.run_user(SOURCE)
		"vstart":
			out = await bot.vision_start()
		"vstep":
			out = await bot.vision_step()
		"vstop":
			out = await bot.vision_stop()
		"pstep":
			out = await bot.plan_step()
		"pbeat":
			out = await bot.plan_beat()
		_:
			out = {"error": "unknown job " + JOB}
	out["notes"] = bot.notes
	out["trail"] = bot.trail
	return out


class Bot extends RefCounted:
	var tree: SceneTree
	var cfg: Dictionary
	var notes: Array = []
	var trail: Array = []
	var rng := RandomNumberGenerator.new()
	var _t0 := 0
	var _vt := -1.0 # game time in a vision playtest (the game is paused between steps)
	var _step := ""

	func _init(t: SceneTree, c: Dictionary) -> void:
		tree = t
		cfg = c
		rng.seed = int(c.get("seed", 1))
		_t0 = Time.get_ticks_msec()

	# ---------- for playtest scripts and to-do lists ----------

	## File a playtester note: kind is cramped, looks_bad, too_hard, glitch,
	## control, animation, numbers, slow, crash or other.
	func note(kind: String, text: String, where: String = "") -> void:
		if _step != "":
			text = _step + ": " + text
		notes.append({"kind": kind, "text": text, "where": where, "t": secs()})

	## Note it when ok is false. Returns ok.
	func expect(ok: bool, kind: String, text: String) -> bool:
		if not ok:
			note(kind, text)
		return ok

	## Seconds since this script started.
	func secs() -> float:
		if _vt >= 0.0:
			return _vt
		return (Time.get_ticks_msec() - _t0) / 1000.0

	## A node by path (from the scene), name or button text.
	func node(what: String) -> Node:
		return _find(what)

	func wait(seconds: float) -> void:
		await tree.create_timer(seconds, true, false, true).timeout

	## Tap a key ("Space", "Left", "W") or an input action ("jump").
	func press(what: String) -> void:
		await hold(what, 0.08)

	## Hold a key or action for some seconds.
	func hold(what: String, seconds: float) -> void:
		send(what, true)
		await wait(seconds)
		send(what, false)
		await tree.process_frame

	## Click a button by name, path or text, like a player. Returns true
	## when the button reacted.
	func click(what: String) -> bool:
		var r: Dictionary = await click_check(what)
		return r.get("pressed", false)

	## Click at a spot on the screen (viewport pixels).
	func click_at(x: float, y: float) -> void:
		var pos := Vector2(x, y)
		var win: Vector2 = tree.root.get_final_transform() * pos
		var mm := InputEventMouseMotion.new()
		mm.position = win
		mm.global_position = win
		Input.parse_input_event(mm)
		await tree.process_frame
		var down := InputEventMouseButton.new()
		down.button_index = MOUSE_BUTTON_LEFT
		down.position = win
		down.global_position = win
		down.pressed = true
		down.button_mask = MOUSE_BUTTON_MASK_LEFT
		Input.parse_input_event(down)
		await tree.process_frame
		var up := down.duplicate()
		up.pressed = false
		up.button_mask = 0
		Input.parse_input_event(up)
		await tree.process_frame
		await tree.process_frame

	## Type text into whatever has focus.
	func type_text(text: String) -> void:
		for ch in text:
			var ev := InputEventKey.new()
			ev.unicode = ch.unicode_at(0)
			ev.keycode = OS.find_keycode_from_string(ch.to_upper()) if ch.length() == 1 else KEY_NONE
			ev.pressed = true
			Input.parse_input_event(ev)
			await tree.process_frame
			var up := ev.duplicate()
			up.pressed = false
			Input.parse_input_event(up)
			await tree.process_frame

	func fps() -> float:
		return Performance.get_monitor(Performance.TIME_FPS)

	## True when some visible text on screen contains text.
	func see(text: String) -> bool:
		var want := text.to_lower()
		for n in _all(tree.root):
			if n is Control and n.is_visible_in_tree():
				var t = n.get("text")
				if t != null and str(t).to_lower().contains(want):
					return true
		return false

	## The player: cfg player, the "player" group, the first CharacterBody,
	## or a node called Player.
	func player() -> Node:
		var hint := str(cfg.get("player", ""))
		if hint != "":
			return _find(hint)
		for g in ["player", "Player"]:
			var list := tree.get_nodes_in_group(g)
			if list.size() > 0:
				return list[0]
		for n in _all(tree.root):
			if n is CharacterBody2D or n is CharacterBody3D:
				return n
		var cs := tree.current_scene
		if cs:
			var n := cs.find_child("Player", true, false)
			if n and (n is Node2D or n is Node3D or n is Control):
				return n
		return null

	## Used by to-do lists.
	func step(label: String) -> void:
		_step = label
		print("[bmo] ", JSON.stringify({"bmo": "step", "text": label}))

	func todo_hold(what: String, seconds: float) -> void:
		if not InputMap.has_action(what) and OS.find_keycode_from_string(what) == KEY_NONE:
			note("control", "there is no key or input action called \"%s\"" % what)
			return
		await hold(what, seconds)

	func todo_see(text: String) -> void:
		for i in 10:
			if see(text):
				return
			await wait(0.1)
		note("control", "expected to see \"%s\" on screen, but nothing says that" % text)

	func todo_check(what: String, prop: String, op: String, want: Variant) -> void:
		var n := _find(what)
		if n == null:
			note("numbers", "can't check %s:%s, there is no %s" % [what, prop, what])
			return
		var v = n.get_indexed(NodePath(prop))
		var ok := false
		var a = v
		var b = want
		if typeof(a) in [TYPE_INT, TYPE_FLOAT] and typeof(b) in [TYPE_INT, TYPE_FLOAT]:
			a = float(a)
			b = float(b)
		elif typeof(b) == TYPE_STRING:
			a = str(a)
		match op:
			"==":
				ok = (abs(a - b) < 0.0001) if typeof(a) == TYPE_FLOAT else a == b
			"!=":
				ok = (abs(a - b) >= 0.0001) if typeof(a) == TYPE_FLOAT else a != b
			"<":
				ok = typeof(a) == TYPE_FLOAT and a < b
			"<=":
				ok = typeof(a) == TYPE_FLOAT and a <= b
			">":
				ok = typeof(a) == TYPE_FLOAT and a > b
			">=":
				ok = typeof(a) == TYPE_FLOAT and a >= b
		if not ok:
			note("numbers", "%s:%s is %s, expected %s %s" % [what, prop, str(v), op, str(want)])

	# ---------- input ----------

	func send(what: String, pressed: bool) -> void:
		if InputMap.has_action(what):
			var ea := InputEventAction.new()
			ea.action = what
			ea.pressed = pressed
			ea.strength = 1.0 if pressed else 0.0
			Input.parse_input_event(ea)
			return
		var code := OS.find_keycode_from_string(what)
		if code == KEY_NONE:
			return
		var ev := InputEventKey.new()
		ev.keycode = code
		ev.physical_keycode = code
		ev.pressed = pressed
		Input.parse_input_event(ev)

	# ---------- finding things ----------

	func _all(from: Node) -> Array:
		var out: Array = []
		var stack: Array = [from]
		while stack.size() > 0:
			var n: Node = stack.pop_back()
			# Leave out B.M.O's probe and the MCP bridge.
			if n.get_parent() == tree.root and (str(n.name).begins_with("Bmo") or str(n.name).to_lower().contains("mcp")):
				continue
			out.append(n)
			var kids := n.get_children()
			kids.reverse()
			stack.append_array(kids)
		return out

	func _find(what: String) -> Node:
		if what == "":
			return null
		if what.begins_with("/"):
			return tree.root.get_node_or_null(what)
		var cs := tree.current_scene
		if cs:
			if str(cs.name) == what:
				return cs
			var n := cs.get_node_or_null(what)
			if n:
				return n
			n = cs.find_child(what, true, false)
			if n:
				return n
		var low := what.to_lower()
		for c in _all(tree.root):
			if c is BaseButton and c.is_visible_in_tree():
				var t = c.get("text")
				if t != null and str(t).strip_edges().to_lower() == low:
					return c
		return null

	func _short(n: Node) -> String:
		var cs := tree.current_scene
		if cs and (cs == n or cs.is_ancestor_of(n)):
			var p := str(cs.get_path_to(n))
			return str(cs.name) if p == "." else p
		return str(n.get_path())

	func _pos(n: Node) -> Variant:
		if n is Node3D:
			return n.global_position
		if n is Node2D or n is Control:
			return n.global_position
		return null

	func _vec(v: Variant) -> Dictionary:
		if v is Vector3:
			return {"x": v.x, "y": v.y, "z": v.z}
		if v is Vector2:
			return {"x": v.x, "y": v.y}
		return {}

	func _text(n: Node) -> String:
		var t = n.get("text")
		return "" if t == null else str(t)

	func _screen_rect(c: Control) -> Rect2:
		var xf: Transform2D = c.get_global_transform_with_canvas()
		return Rect2(xf.origin, c.size * xf.get_scale())

	## Whether pressing the button does anything: a connected signal, a
	## script that handles presses, or a kind of button that works by itself.
	func _wired(b: BaseButton) -> bool:
		if b is MenuButton or b is OptionButton or b is ColorPickerButton:
			return true
		if b is LinkButton and b.uri != "":
			return true
		if b.toggle_mode:
			return true
		for sig in ["pressed", "button_down", "button_up", "toggled"]:
			if b.get_signal_connection_list(sig).size() > 0:
				return true
		var s: Script = b.get_script()
		while s != null:
			for m in s.get_script_method_list():
				if m.name in ["_pressed", "_toggled", "_gui_input", "_input", "_unhandled_input"]:
					return true
			s = s.get_base_script()
		return false

	func _health(n: Node) -> Dictionary:
		for prop in _names(["health", "hp", "life", "hit_points"]):
			var v = n.get(prop)
			if typeof(v) == TYPE_INT or typeof(v) == TYPE_FLOAT:
				var mx = null
				for m in _names(["max_health", "max_hp", "health_max", "max_life", "maximum_health"]):
					var mv = n.get(m)
					if typeof(mv) == TYPE_INT or typeof(mv) == TYPE_FLOAT:
						mx = mv
						break
				return {"path": str(n.get_path()), "name": _short(n), "prop": prop, "value": v, "max": mx}
		return {}

	## The game's own tests: bmo/playtest.gd, bmo/tests/*.gd, bmo/replays/*.gd.
	func _test_files() -> Array:
		var out: Array = []
		if ResourceLoader.exists("res://bmo/playtest.gd"):
			out.append("res://bmo/playtest.gd")
		for dir in ["res://bmo/tests", "res://bmo/replays"]:
			var d := DirAccess.open(dir)
			if d == null:
				continue
			var names: Array = []
			for f in d.get_files():
				if f.ends_with(".gd"):
					names.append(f)
			names.sort()
			for f in names:
				out.append(dir + "/" + f)
		return out

	## GDScript names plus the C# spellings (Health, MaxHealth, HP), so C# games are read too.
	func _names(base: Array) -> Array:
		var out: Array = []
		for b in base:
			out.append(b)
			out.append(str(b).to_pascal_case())
			if str(b).length() <= 2:
				out.append(str(b).to_upper())
		return out

	## Other numbers that should never go below zero.
	func _resources(n: Node) -> Array:
		var out: Array = []
		if n.get_script() == null:
			return out
		for prop in _names(["ammo", "coins", "gold", "money", "mana", "stamina", "lives", "keys", "gems", "score", "energy"]):
			var v = n.get(prop)
			if typeof(v) == TYPE_INT or typeof(v) == TYPE_FLOAT:
				out.append({"path": str(n.get_path()), "name": _short(n), "prop": prop, "value": v, "max": null})
		return out

	# ---------- jobs ----------

	func scan() -> Dictionary:
		var vp := tree.root.get_visible_rect().size
		var out := {"viewport": {"w": vp.x, "h": vp.y}, "scene": "", "buttons": [], "actions": [], "player": {}, "health": [], "resources": [], "issues": []}
		if tree.current_scene:
			out.scene = tree.current_scene.scene_file_path
		for a in InputMap.get_actions():
			var s := String(a)
			if not s.begins_with("ui_") and not s.begins_with("spatial_editor"):
				out.actions.append(s)
		var p := player()
		if p:
			out.player = {"path": str(p.get_path()), "name": _short(p), "dim": 3 if p is Node3D else 2, "pos": _vec(_pos(p)), "side_view": false}
			var sc: Script = p.get_script()
			if sc and sc is GDScript:
				var code: String = sc.source_code
				out.player.side_view = code.contains("gravity") or code.contains("is_on_floor") or code.contains("jump")
		out.tests = _test_files()
		var deep: bool = cfg.get("deep", false)
		var playing: Array = []
		var buttons: Array = []
		for n in _all(tree.root):
			if n is BaseButton and n.is_visible_in_tree():
				buttons.append(n)
				out.buttons.append({"path": str(n.get_path()), "name": _short(n), "text": _text(n), "disabled": n.disabled, "wired": _wired(n)})
			var h := _health(n)
			if not h.is_empty():
				out.health.append(h)
			out.resources.append_array(_resources(n))
			if deep:
				_deep(n, out.issues, vp)
				if n is AnimationPlayer and n.is_playing() and n.get_playing_speed() != 0.0:
					playing.append([n, n.current_animation, n.current_animation_position])
		if deep:
			_overlaps(buttons, out.issues)
			if playing.size() > 0:
				await wait(0.5)
				for e in playing:
					var ap: AnimationPlayer = e[0]
					if is_instance_valid(ap) and ap.is_playing() and ap.current_animation == e[1] and is_equal_approx(ap.current_animation_position, e[2]):
						out.issues.append({"kind": "animation", "text": "%s is playing \"%s\" but it isn't moving (stuck at %.2f s)" % [_short(ap), e[1], e[2]], "where": str(ap.get_path())})
		return out

	func _add(issues: Array, kind: String, text: String, n: Node) -> void:
		var same := 0
		for i in issues:
			if i.kind == kind:
				same += 1
		if same < 8:
			issues.append({"kind": kind, "text": text, "where": str(n.get_path())})

	func _deep(n: Node, issues: Array, vp: Vector2) -> void:
		if n is AnimationPlayer:
			_anim_issues(n, issues)
		elif n is AnimationTree:
			if n.active and n.anim_player != NodePath("") and n.get_node_or_null(n.anim_player) == null:
				_add(issues, "animation", "%s points at an AnimationPlayer that isn't there (%s)" % [_short(n), n.anim_player], n)
			elif n.active and n.tree_root == null:
				_add(issues, "animation", "%s is on but has no animation tree in it" % _short(n), n)
		elif n is AnimatedSprite2D or n is AnimatedSprite3D:
			if n.is_visible_in_tree():
				if n.sprite_frames == null:
					_add(issues, "animation", "%s has no frames, so it shows nothing" % _short(n), n)
				elif not n.sprite_frames.has_animation(n.animation):
					_add(issues, "animation", "%s is set to play \"%s\", which it doesn't have" % [_short(n), n.animation], n)
				elif n.sprite_frames.get_frame_count(n.animation) == 0:
					_add(issues, "animation", "%s: animation \"%s\" has no pictures" % [_short(n), n.animation], n)
		if (n is Sprite2D or n is Sprite3D or n is TextureRect) and n.is_visible_in_tree() and n.texture == null:
			_add(issues, "looks_bad", "%s has no picture (its texture is empty)" % _short(n), n)
		if n is MeshInstance3D and n.is_visible_in_tree() and n.mesh == null:
			_add(issues, "looks_bad", "%s has no mesh, so it's invisible" % _short(n), n)
		if n is Node2D or n is Node3D:
			var p = n.global_position
			if is_nan(p.x) or is_nan(p.y) or (p is Vector3 and is_nan(p.z)):
				_add(issues, "glitch", "%s has a broken position (NaN)" % _short(n), n)
		if (n is BaseButton or n is Label or n is LineEdit) and n.is_visible_in_tree():
			var r := _screen_rect(n)
			var screen := Rect2(Vector2.ZERO, vp).grow(2)
			if r.get_area() > 0 and r.intersects(screen) and not screen.encloses(r):
				_add(issues, "looks_bad", "%s is partly off the screen" % _short(n), n)
			elif r.get_area() > 0 and not r.intersects(screen) and n is BaseButton:
				_add(issues, "looks_bad", "%s is off the screen, so players can't reach it" % _short(n), n)
			if n is Label or n is Button:
				_cut_text(n, issues)

	func _cut_text(c: Control, issues: Array) -> void:
		var text := _text(c)
		if text == "":
			return
		if c is Label and (c.autowrap_mode != TextServer.AUTOWRAP_OFF):
			return
		var clips := false
		if c is Label:
			clips = c.clip_text or c.text_overrun_behavior != TextServer.OVERRUN_NO_TRIMMING
		elif c is Button:
			clips = c.clip_text or c.text_overrun_behavior != TextServer.OVERRUN_NO_TRIMMING
		if not clips:
			return
		var font: Font = c.get_theme_font("font")
		var size := c.get_theme_font_size("font_size")
		if font == null:
			return
		var room := c.size.x
		if c is Button:
			var sb: StyleBox = c.get_theme_stylebox("normal")
			if sb:
				room -= sb.get_margin(SIDE_LEFT) + sb.get_margin(SIDE_RIGHT)
		for line in text.split("\n"):
			if font.get_string_size(line, HORIZONTAL_ALIGNMENT_LEFT, -1, size).x > room + 1:
				_add(issues, "looks_bad", "%s: the text \"%s\" doesn't fit and is cut off" % [_short(c), line.left(40)], c)
				return

	func _overlaps(buttons: Array, issues: Array) -> void:
		var rects := []
		for b in buttons:
			rects.append(_screen_rect(b))
		var found := 0
		for i in buttons.size():
			for j in range(i + 1, buttons.size()):
				var a: Node = buttons[i]
				var b: Node = buttons[j]
				if a.is_ancestor_of(b) or b.is_ancestor_of(a):
					continue
				var inter: Rect2 = rects[i].intersection(rects[j])
				var small: float = min(rects[i].get_area(), rects[j].get_area())
				if small > 0 and inter.get_area() > small * 0.3 and found < 4:
					found += 1
					_add(issues, "looks_bad", "buttons %s and %s overlap" % [_short(a), _short(b)], a)

	func _anim_issues(ap: AnimationPlayer, issues: Array) -> void:
		var base: Node = ap.get_node_or_null(ap.root_node)
		if base == null:
			_add(issues, "animation", "%s: its root node (%s) is missing, so none of its animations can play" % [_short(ap), ap.root_node], ap)
			return
		var count := 0
		for aname in ap.get_animation_list():
			var anim := ap.get_animation(aname)
			if anim == null:
				continue
			for i in anim.get_track_count():
				if count >= 6:
					return
				if not anim.track_is_enabled(i):
					continue
				var tp := anim.track_get_path(i)
				var tt := anim.track_get_type(i)
				var names := str(tp.get_concatenated_names())
				var sub := str(tp.get_concatenated_subnames())
				var target: Node = base.get_node_or_null(NodePath(names)) if names != "" else base
				var why := ""
				if target == null:
					why = "moves %s, which doesn't exist" % names
				elif tt in [Animation.TYPE_POSITION_3D, Animation.TYPE_ROTATION_3D, Animation.TYPE_SCALE_3D] and target is Skeleton3D and sub != "" and target.find_bone(sub) < 0:
					why = "moves the bone %s, which %s doesn't have" % [sub, target.name]
				elif tt == Animation.TYPE_BLEND_SHAPE and target is MeshInstance3D and sub != "" and target.find_blend_shape_by_name(sub) < 0:
					why = "uses the blend shape %s, which %s doesn't have" % [sub, target.name]
				elif (tt == Animation.TYPE_VALUE or tt == Animation.TYPE_BEZIER) and sub != "":
					var first := sub.split(":")[0]
					if not (first in target):
						why = "changes %s, which %s doesn't have" % [first, target.name]
				elif tt == Animation.TYPE_METHOD:
					for k in anim.track_get_key_count(i):
						var m := str(anim.method_track_get_name(i, k))
						if not target.has_method(m):
							why = "calls %s(), which %s doesn't have" % [m, target.name]
							break
				if why != "":
					count += 1
					_add(issues, "animation", "animation \"%s\" (%s) %s" % [aname, _short(ap), why], ap)
		if ap.autoplay != "" and not ap.has_animation(ap.autoplay):
			_add(issues, "animation", "%s starts with \"%s\", which isn't there" % [_short(ap), ap.autoplay], ap)

	func click_check(what: String) -> Dictionary:
		var b := _find(what)
		if b == null:
			if _step != "":
				note("control", "there is no button called \"%s\" on screen" % what)
			return {"found": false}
		if not (b is Control):
			return {"found": true, "pressed": false, "why": "not a button"}
		var res := {"found": true, "path": str(b.get_path()), "name": _short(b), "text": _text(b), "pressed": false, "wired": true, "disabled": false}
		if b is BaseButton:
			res.wired = _wired(b)
			res.disabled = b.disabled
		var got := [false]
		var cb := func(): got[0] = true
		if b is BaseButton:
			b.pressed.connect(cb)
		var r := _screen_rect(b)
		var center := r.get_center()
		res.at = {"x": center.x, "y": center.y}
		if not Rect2(Vector2.ZERO, tree.root.get_visible_rect().size).has_point(center):
			res.why = "off the screen"
		await click_at(center.x, center.y)
		var top: Control = null
		if tree.root.has_method("gui_get_hovered_control"):
			top = tree.root.gui_get_hovered_control()
		if is_instance_valid(b) and b is BaseButton and b.pressed.is_connected(cb):
			b.pressed.disconnect(cb)
		res.pressed = got[0]
		if not got[0] and top != null and is_instance_valid(b) and top != b and not b.is_ancestor_of(top):
			res.covered_by = _short(top)
		if _step != "" and not got[0]:
			note("control", "clicked %s but it didn't react%s" % [res.name, (" (" + str(res.covered_by) + " is on top of it)") if res.has("covered_by") else ""])
		return res

	func move_test() -> Dictionary:
		var p := player()
		if p == null:
			return {"player": ""}
		var path := str(p.get_path())
		var dirs := {
			"left": ["Left", "A", "ui_left", "move_left", "left", "walk_left", "run_left"],
			"right": ["Right", "D", "ui_right", "move_right", "right", "walk_right", "run_right"],
			"up": ["Up", "W", "ui_up", "move_up", "up", "move_forward", "forward", "walk_up"],
			"down": ["Down", "S", "ui_down", "move_down", "down", "move_back", "back", "backward", "walk_down"],
		}
		var out := {"player": path, "name": _short(p), "dim": 3 if p is Node3D else 2, "moves": {}, "start": _vec(_pos(p))}
		# Each way is measured from the start spot: the player is put back
		# after each try (this is the run's throwaway copy of the game).
		for d in ["left", "right", "up", "down"]:
			var keys: Array = []
			for k in dirs[d]:
				if k[0] == k[0].to_upper() or InputMap.has_action(k):
					keys.append(k)
			var pn := tree.root.get_node_or_null(path)
			if pn == null:
				out.gone = d
				break
			var before = _pos(pn)
			for k in keys:
				send(k, true)
			await wait(0.6)
			for k in keys:
				send(k, false)
			await wait(0.15)
			pn = tree.root.get_node_or_null(path)
			if pn == null:
				out.gone = d
				break
			var after = _pos(pn)
			out.moves[d] = {"dist": (after - before).length(), "dx": after.x - before.x, "dy": after.y - before.y}
			if "velocity" in pn:
				pn.velocity = pn.velocity * 0
			pn.global_position = before
			await tree.process_frame
		return out

	func mash(seconds: float) -> Dictionary:
		var pool: Array = cfg.get("keys", ["Left", "Right", "Up", "Down", "W", "A", "S", "D", "Space", "Enter", "Shift", "E", "Q", "F", "R", "J", "K", "1", "2"])
		pool = pool + cfg.get("actions", [])
		var vp := tree.root.get_visible_rect().size
		var clicks: bool = cfg.get("clicks", true)
		var w := _watcher()
		var held: Array = []
		var end := Time.get_ticks_msec() + int(seconds * 1000)
		while Time.get_ticks_msec() < end:
			for h in held:
				_rec(w, h, false)
			held.clear()
			for i in rng.randi_range(1, 2):
				var k: String = pool[rng.randi() % pool.size()]
				_rec(w, k, true)
				held.append(k)
			if clicks and rng.randf() < 0.2:
				var x := snappedf(rng.randf() * vp.x, 1)
				var y := snappedf(rng.randf() * vp.y, 1)
				w.trace.append({"t": snappedf(secs(), 0.01), "click_at": [x, y]})
				w.out.inputs += 1
				await click_at(x, y)
			for s in rng.randi_range(1, 5):
				await wait(0.1)
				_tick(w, ", ".join(held))
		for h in held:
			_rec(w, h, false)
		await tree.process_frame
		return _done(w)

	## Replays a recorded trace with its timing, watching the same things
	## as mash. Used by replay tests.
	func replay(trace: Array) -> Dictionary:
		var w := _watcher()
		var t0 := secs()
		var held: Dictionary = {}
		for e in trace:
			var at := float(e.get("t", 0.0))
			while secs() - t0 < at:
				await wait(0.05)
				_tick(w, ", ".join(held.keys()))
			if e.has("click_at"):
				await click_at(float(e.click_at[0]), float(e.click_at[1]))
			elif e.has("click"):
				await click_check(str(e.click))
			elif e.has("key"):
				send(str(e.key), bool(e.get("down", true)))
				if e.get("down", true):
					held[str(e.key)] = true
				else:
					held.erase(str(e.key))
		for k in held.keys():
			send(k, false)
		for i in 10:
			await wait(0.1)
			_tick(w, "")
		return _done(w)

	func _rec(w: Dictionary, k: String, down: bool) -> void:
		send(k, down)
		w.trace.append({"t": snappedf(secs(), 0.01), "key": k, "down": down})
		if down:
			w.out.inputs += 1

	func _watcher() -> Dictionary:
		var p := player()
		var w := {
			"out": {"inputs": 0, "issues": [], "deaths": [], "scenes": [], "min_fps": 0.0, "min_fps_keys": "", "fell": false},
			"said": {}, "trace": [], "dead": false, "min_fps": 100000.0,
			"p_path": str(p.get_path()) if p else "",
			"scene": tree.current_scene.scene_file_path if tree.current_scene else "",
			"last_pos": _pos(p) if p else null,
			"home": _pos(p) if p else null,
			"sig": "", "still_since": secs(),
			"health": cfg.get("health", []) + cfg.get("resources", []),
		}
		w.sig = _screen_sig(w)
		return w

	func _done(w: Dictionary) -> Dictionary:
		w.out.min_fps = 0.0 if w.min_fps == 100000.0 else w.min_fps
		w.out.seconds = secs()
		w.out.trace = w.trace
		return w.out

	## What the screen shows, in short: player spot, scene, visible text and
	## watched numbers. When it stays the same while input goes in, the
	## game may be soft-locked.
	func _screen_sig(w: Dictionary) -> String:
		var parts: Array = [w.scene]
		var pn := tree.root.get_node_or_null(str(w.p_path)) if w.p_path != "" else null
		if pn:
			var pos = _pos(pn)
			if pos != null:
				parts.append(str(pos.round()))
		var n := 0
		for c in _all(tree.root):
			if n > 60:
				break
			if c is Label or c is RichTextLabel or c is BaseButton:
				if c.is_visible_in_tree():
					parts.append(_text(c))
					n += 1
			elif c is Node2D or c is Node3D:
				if (c is CharacterBody2D or c is RigidBody2D or c is CharacterBody3D or c is RigidBody3D or c is AnimatedSprite2D) and n < 60:
					var cp = _pos(c)
					if cp != null:
						parts.append(str(cp.round()))
						n += 1
		for h in w.health:
			var hn := tree.root.get_node_or_null(str(h.path))
			if hn:
				parts.append(str(hn.get(str(h.prop))))
		return "|".join(parts)

	func _tick(w: Dictionary, keys: String) -> void:
		var out: Dictionary = w.out
		var t := secs()
		var f := fps()
		if t > 0.5 and f > 0 and f < w.min_fps:
			w.min_fps = f
			out.min_fps_keys = keys
		var cs := tree.current_scene.scene_file_path if tree.current_scene else ""
		var changed_scene := false
		if cs != w.scene:
			w.scene = cs
			changed_scene = true
			out.scenes.append({"t": t, "scene": cs})
			var low := cs.get_file().to_lower()
			if not w.dead and (low.contains("over") or low.contains("death") or low.contains("dead") or low.contains("lose") or low.contains("died")):
				w.dead = true
				out.deaths.append({"t": t, "how": "the game went to " + cs.get_file()})
		var died_now := false
		if w.p_path != "" and not w.dead:
			var pn := tree.root.get_node_or_null(str(w.p_path))
			if pn == null:
				w.dead = true
				died_now = true
				out.deaths.append({"t": t, "how": "the player was removed"})
			else:
				var pos = _pos(pn)
				if pos != null:
					if is_nan(pos.x) or is_nan(pos.y):
						_flag(w, "glitch", "the player's position broke (NaN) while pressing %s" % keys, str(w.p_path))
					elif pos is Vector3 and pos.y < float(cfg.get("fall_y", -200.0)):
						out.fell = true
						_flag(w, "glitch", "the player fell out of the world (y = %.0f) while pressing %s" % [pos.y, keys], str(w.p_path))
					elif pos is Vector2 and abs(pos.y) > float(cfg.get("fall_2d", 20000.0)):
						out.fell = true
						_flag(w, "glitch", "the player went far off the map (y = %.0f) while pressing %s" % [pos.y, keys], str(w.p_path))
					elif w.last_pos != null and typeof(w.last_pos) == typeof(pos) and not changed_scene:
						_moved(w, pn, w.last_pos, pos, keys)
					w.last_pos = pos
		for h in w.health:
			var hn := tree.root.get_node_or_null(str(h.path))
			if hn == null:
				continue
			var v = hn.get(str(h.prop))
			if typeof(v) != TYPE_INT and typeof(v) != TYPE_FLOAT:
				continue
			if v < 0:
				_flag(w, "numbers", "%s's %s went below zero (%s)" % [h.name, h.prop, str(v)], str(h.path))
			if h.get("max") != null and v > h.max:
				_flag(w, "numbers", "%s's %s is %s, over its max of %s" % [h.name, h.prop, str(v), str(h.max)], str(h.path))
			if str(h.path) == w.p_path and str(h.prop).to_snake_case() in ["health", "hp", "life", "hit_points"] and v <= 0 and not w.dead:
				w.dead = true
				out.deaths.append({"t": t, "how": "health reached %s" % str(v)})
		# Soft lock: input keeps going in, nothing on screen changes.
		var sig := _screen_sig(w)
		if sig != w.sig or died_now or changed_scene:
			w.sig = sig
			w.still_since = t
		elif keys != "" and t - w.still_since > float(cfg.get("softlock_s", 8.0)):
			_flag(w, "glitch", "soft lock: nothing on screen reacted to %.0f s of button mashing (last keys %s)" % [t - w.still_since, keys], "")

	## Teleports and walking through walls, between two player samples.
	func _moved(w: Dictionary, pn: Node, a: Variant, b: Variant, keys: String) -> void:
		var d: float = (b - a).length()
		var far := float(cfg.get("teleport_3d", 8.0)) if b is Vector3 else float(cfg.get("teleport_2d", 400.0))
		# Back at the start spot in one go: the game respawned the player.
		var near := 1.5 if b is Vector3 else 80.0
		if d > far and w.home != null and typeof(w.home) == typeof(b) and (b - w.home).length() < near:
			w.out.deaths.append({"t": secs(), "how": "the player was sent back to the start (respawn)"})
			return
		if d > far:
			_flag(w, "glitch", "the player jumped %.0f %s in a moment (teleport?) while pressing %s" % [d, "m" if b is Vector3 else "px", keys], str(w.p_path))
			return
		if d < 0.001 or not (pn is CollisionObject2D or pn is CollisionObject3D):
			return
		var hit := {}
		if pn is CollisionObject2D:
			var q := PhysicsRayQueryParameters2D.create(a, b, pn.collision_mask, [pn.get_rid()])
			hit = pn.get_world_2d().direct_space_state.intersect_ray(q)
		else:
			var q3 := PhysicsRayQueryParameters3D.create(a, b, pn.collision_mask, [pn.get_rid()])
			hit = pn.get_world_3d().direct_space_state.intersect_ray(q3)
		if hit.is_empty():
			return
		var col = hit.get("collider")
		if not (col is StaticBody2D or col is StaticBody3D):
			return
		# One-way platforms are meant to be passed through.
		if col is CollisionObject2D:
			var owner_id: int = col.shape_find_owner(int(hit.get("shape", 0)))
			if col.is_shape_owner_one_way_collision_enabled(owner_id):
				return
		_flag(w, "glitch", "the player went through %s (clipped through a wall) while pressing %s" % [_short(col), keys], _short(col))

	func _flag(w: Dictionary, kind: String, text: String, where: String) -> void:
		var key := kind + where + text.left(24)
		if w.said.has(key):
			return
		w.said[key] = true
		w.out.issues.append({"kind": kind, "text": text, "where": where, "t": secs(), "trace": w.trace.duplicate()})

	# ---------- vision playtest: lockstep for a game-playing model ----------
	# The game is paused (tree.paused) while the model looks at a frame. A
	# step runs exactly 200 ms of game time: six 33 ms slices, each with its
	# keys held, then pauses again and sends back the next frame. A node
	# under the root (BmoStepper) keeps the held keys, the cursor, the game
	# clock and the watcher between steps.

	func vision_start() -> Dictionary:
		var st := tree.root.get_node_or_null("BmoStepper")
		if st == null:
			st = Node.new()
			st.name = "BmoStepper"
			st.process_mode = Node.PROCESS_MODE_ALWAYS
			tree.root.add_child(st)
		var vp := tree.root.get_visible_rect().size
		_vt = 0.0
		st.set_meta("held", [])
		st.set_meta("cursor", vp / 2.0)
		st.set_meta("gt", 0.0)
		st.set_meta("w", _watcher())
		st.set_meta("sent", 0)
		tree.paused = true
		var controls: Array = []
		for a in InputMap.get_actions():
			var keys: Array = []
			for ev in InputMap.action_get_events(a):
				if ev is InputEventKey:
					var code: int = ev.physical_keycode if ev.physical_keycode != KEY_NONE else ev.keycode
					if code != KEY_NONE:
						keys.append(OS.get_keycode_string(code))
				elif ev is InputEventMouseButton:
					var mb: String = {MOUSE_BUTTON_LEFT: "LB", MOUSE_BUTTON_RIGHT: "RB", MOUSE_BUTTON_MIDDLE: "MB"}.get(ev.button_index, "")
					if mb != "":
						keys.append(mb)
			if keys.size() > 0:
				controls.append({"action": String(a), "keys": keys})
		var buttons := 0
		for n in _all(tree.root):
			if n is BaseButton and n.is_visible_in_tree():
				buttons += 1
		var fr: String = await _frame()
		return {"controls": controls, "buttons": buttons, "game": str(ProjectSettings.get_setting("application/config/name", "")), "frame": fr}

	func vision_step() -> Dictionary:
		var st := tree.root.get_node_or_null("BmoStepper")
		if st == null:
			return {"error": "the vision stepper is gone (did the game restart?)"}
		var w: Dictionary = st.get_meta("w")
		_vt = float(st.get_meta("gt", 0.0))
		var vp := tree.root.get_visible_rect().size
		var held: Array = st.get_meta("held", [])
		var cursor: Vector2 = st.get_meta("cursor", vp / 2.0)
		var chunks: Array = cfg.get("chunks", [])
		# Lumine2 moves the mouse in OS counts for a 1920-wide screen.
		var k := vp.x / 1920.0
		var d := Vector2(float(cfg.get("dx", 0)), float(cfg.get("dy", 0))) * k / 6.0
		var wheel := int(cfg.get("wheel", 0))
		var per: int = maxi(1, int(round(Engine.physics_ticks_per_second / 30.0)))
		tree.paused = false
		var at: Array = cfg.get("at", [])
		if at.size() == 2:
			# at is a share of the picture, which has black bars when the
			# game keeps its shape in a window of another shape.
			cursor = tree.root.get_final_transform().affine_inverse() * (Vector2(clampf(float(at[0]), 0.0, 1.0), clampf(float(at[1]), 0.0, 1.0)) * Vector2(tree.root.get_texture().get_size()))
			var am := InputEventMouseMotion.new()
			am.position = tree.root.get_final_transform() * cursor
			am.global_position = am.position
			Input.parse_input_event(am)
			await tree.process_frame
		for i in 6:
			var want: Array = []
			if i < chunks.size() and chunks[i] is Array:
				for key in chunks[i]:
					want.append(str(key))
			for key in held:
				if not want.has(key):
					_vkey(key, false, cursor, want)
			for key in want:
				if not held.has(key):
					_vkey(key, true, cursor, want)
			held = want
			if d != Vector2.ZERO:
				cursor = (cursor + d).clamp(Vector2.ZERO, vp)
				var win: Vector2 = tree.root.get_final_transform() * cursor
				var mm := InputEventMouseMotion.new()
				mm.position = win
				mm.global_position = win
				mm.relative = d
				mm.screen_relative = d
				mm.button_mask = _vmask(want)
				Input.parse_input_event(mm)
			if i == 0 and wheel != 0:
				for n in maxi(1, absi(wheel) / 120):
					var wb := InputEventMouseButton.new()
					wb.button_index = MOUSE_BUTTON_WHEEL_UP if wheel > 0 else MOUSE_BUTTON_WHEEL_DOWN
					wb.position = tree.root.get_final_transform() * cursor
					wb.global_position = wb.position
					wb.pressed = true
					Input.parse_input_event(wb)
					var wu := wb.duplicate()
					wu.pressed = false
					Input.parse_input_event(wu)
			for f in per:
				await tree.physics_frame
			_vt += 1.0 / 30.0
			_tick(w, " ".join(held))
		tree.paused = true
		st.set_meta("held", held)
		st.set_meta("cursor", cursor)
		st.set_meta("gt", _vt)
		var issues: Array = w.out.issues
		var sent := int(st.get_meta("sent", 0))
		st.set_meta("sent", issues.size())
		var fresh: Array = []
		for j in range(sent, issues.size()):
			var it: Dictionary = issues[j].duplicate()
			it.erase("trace")
			fresh.append(it)
		var fr: String = await _frame()
		return {"frame": fr, "issues": fresh, "deaths": w.out.deaths.size(), "t": _vt}

	func vision_stop() -> Dictionary:
		var st := tree.root.get_node_or_null("BmoStepper")
		if st:
			var cursor: Vector2 = st.get_meta("cursor", Vector2.ZERO)
			for key in st.get_meta("held", []):
				_vkey(key, false, cursor, [])
			st.queue_free()
		tree.paused = false
		return {"ok": true}

	func _vmask(keys: Array) -> int:
		var m := 0
		if keys.has("LB"):
			m |= MOUSE_BUTTON_MASK_LEFT
		if keys.has("RB"):
			m |= MOUSE_BUTTON_MASK_RIGHT
		if keys.has("MB"):
			m |= MOUSE_BUTTON_MASK_MIDDLE
		return m

	func _vkey(key: String, down: bool, cursor: Vector2, now: Array) -> void:
		var b: int = {"LB": MOUSE_BUTTON_LEFT, "RB": MOUSE_BUTTON_RIGHT, "MB": MOUSE_BUTTON_MIDDLE}.get(key, 0)
		if b == 0:
			send(key, down)
			return
		var ev := InputEventMouseButton.new()
		ev.button_index = b
		ev.position = tree.root.get_final_transform() * cursor
		ev.global_position = ev.position
		ev.pressed = down
		ev.button_mask = _vmask(now)
		Input.parse_input_event(ev)

	## The current frame as a JPEG (base64), scaled down to cfg.width. With
	## cfg.min_width, a small window is blown up by whole steps, so tiny pixel
	## text can be read.
	func _frame() -> String:
		await tree.process_frame
		await tree.process_frame
		var img := tree.root.get_texture().get_image()
		if img == null or img.is_empty():
			return ""
		var width := int(cfg.get("width", 640))
		if width > 0 and img.get_width() > width:
			img.resize(width, maxi(1, int(img.get_height() * width / img.get_width())), Image.INTERPOLATE_BILINEAR)
		var least := int(cfg.get("min_width", 0))
		if least > 0 and img.get_width() < least:
			var up := ceili(float(least) / img.get_width())
			img.resize(img.get_width() * up, img.get_height() * up, Image.INTERPOLATE_NEAREST)
		return Marshalls.raw_to_base64(img.save_jpg_to_buffer(0.9 if least > 0 else 0.8))

	# ---------- vision playtest: turns for a planning model ----------
	# The same pause as above, but a turn is a few clicks and then a wait of
	# up to a minute of game time. Waiting can run faster than the wall clock;
	# each drawn frame still covers at most MAX_FRAME seconds of game time, so
	# the game plays out as it would for a person. Positions are shares of the
	# picture, 0 to 1. The model gets what is on screen (texts, buttons and
	# where they are), never values from inside the game.

	const MAX_FRAME := 0.05

	func plan_step() -> Dictionary:
		var st := tree.root.get_node_or_null("BmoStepper")
		if st == null:
			return {"error": "the vision stepper is gone (did the game restart?)"}
		_vt = float(st.get_meta("gt", 0.0))
		tree.paused = false
		var did: Array = []
		var end := {"why": "", "ran": 0.0}
		# A slow game (software rendering) gives little game time per wall
		# second. The turn ends at this deadline with the game time it got, so
		# the caller's time limit is never hit.
		var until := Time.get_ticks_msec() + int(float(cfg.get("max_wall", 60.0)) * 1000.0)
		for a in cfg.get("acts", []):
			if Time.get_ticks_msec() >= until:
				break
			var before := _texts(_items())
			await _act(a)
			end = await _run(float(a.get("settle", 0.4)), 1.0, {}, until)
			did.append(_changes(before, _texts(_items())))
			if end.why != "":
				break
		if end.why == "":
			end = await _run(float(cfg.get("wait", 0.0)), float(cfg.get("speed", 1.0)), _button_set(_items()), until)
		tree.paused = true
		st.set_meta("gt", _vt)
		var fr: String = await _frame()
		return {"frame": fr, "items": _items(), "did": did, "ran": end.ran, "why": end.why, "t": _vt}

	## One frame of play. Games that watch the clock take a long pause for
	## time away and give free progress for it; a beat now and then stops that.
	func plan_beat() -> Dictionary:
		if tree.root.get_node_or_null("BmoStepper") == null or not tree.paused:
			return {"ok": false}
		tree.paused = false
		await tree.process_frame
		await tree.process_frame
		tree.paused = true
		return {"ok": true}

	func _act(a: Dictionary) -> void:
		if str(a.get("key", "")) != "":
			send(str(a.key), true)
			await wait(0.08)
			send(str(a.key), false)
			return
		var px := Vector2(tree.root.get_texture().get_size())
		var win := Vector2(clampf(float(a.get("x", 0.5)), 0.0, 1.0), clampf(float(a.get("y", 0.5)), 0.0, 1.0)) * px
		_mouse_to(win, 0)
		await tree.process_frame
		await tree.process_frame
		if int(a.get("scroll", 0)) != 0:
			for i in absi(int(a.scroll)):
				_mouse_button(MOUSE_BUTTON_WHEEL_DOWN if int(a.scroll) > 0 else MOUSE_BUTTON_WHEEL_UP, win, true)
				_mouse_button(MOUSE_BUTTON_WHEEL_DOWN if int(a.scroll) > 0 else MOUSE_BUTTON_WHEEL_UP, win, false)
				await tree.process_frame
			return
		_mouse_button(MOUSE_BUTTON_LEFT, win, true)
		await tree.process_frame
		await tree.process_frame
		if a.has("x2"):
			var to := Vector2(clampf(float(a.x2), 0.0, 1.0), clampf(float(a.get("y2", 0.5)), 0.0, 1.0)) * px
			for i in 8:
				_mouse_to(win.lerp(to, (i + 1) / 8.0), MOUSE_BUTTON_MASK_LEFT)
				await tree.process_frame
			win = to
		_mouse_button(MOUSE_BUTTON_LEFT, win, false)
		await tree.process_frame

	func _mouse_to(win: Vector2, mask: int) -> void:
		var mm := InputEventMouseMotion.new()
		mm.position = win
		mm.global_position = win
		mm.button_mask = mask
		Input.parse_input_event(mm)

	func _mouse_button(b: int, win: Vector2, down: bool) -> void:
		var ev := InputEventMouseButton.new()
		ev.button_index = b
		ev.position = win
		ev.global_position = win
		ev.pressed = down
		ev.button_mask = MOUSE_BUTTON_MASK_LEFT if down and b == MOUSE_BUTTON_LEFT else 0
		Input.parse_input_event(ev)

	## Lets the game run. Stops early when the win or lose text shows, or when
	## a button that wasn't in known comes up (a choice to make).
	func _run(seconds: float, speed: float, known: Dictionary, until: int) -> Dictionary:
		var scale0 := Engine.time_scale
		var fps0 := Engine.max_fps
		var fast := speed > 1.0 and seconds > 1.0
		if fast:
			Engine.max_fps = 0
		var ran := 0.0
		var next := 0.25
		var why := ""
		var frame_s := 1.0 / 60.0
		var last := Time.get_ticks_usec()
		while ran < seconds and Time.get_ticks_msec() < until:
			await tree.process_frame
			ran += tree.root.get_process_delta_time()
			if fast:
				var now := Time.get_ticks_usec()
				frame_s = lerpf(frame_s, (now - last) / 1000000.0, 0.1)
				last = now
				Engine.time_scale = scale0 * clampf(MAX_FRAME / maxf(frame_s, 0.0001), 1.0, speed)
			if ran >= next:
				next = ran + 0.5
				why = _ended()
				if why == "" and not known.is_empty() and ran > 1.0:
					for b in _button_set(_items()):
						if not known.has(b):
							why = "new"
				if why != "":
					break
		if why == "":
			why = _ended()
		if fast:
			Engine.time_scale = scale0
			Engine.max_fps = fps0
		_vt += ran
		return {"why": why, "ran": ran}

	func _ended() -> String:
		for k in ["win", "lose"]:
			var t := str(cfg.get(k + "_text", ""))
			if t != "" and see(t):
				return k
		return ""

	## Texts and buttons a player can see now, in drawing order, with their
	## place as shares of the picture. Anything scrolled out of view or under
	## a box that takes the mouse is left out.
	func _items() -> Array:
		var px := Vector2(tree.root.get_texture().get_size())
		if px.x < 1.0 or px.y < 1.0:
			return []
		var found: Array = []
		var blocks: Array = []
		var order := 0
		for n in _all(tree.root):
			if not (n is Control) or not n.is_visible_in_tree():
				continue
			order += 1
			var r := _seen_rect(n, Rect2(Vector2.ZERO, px))
			if r.size.x < 2.0 or r.size.y < 2.0:
				continue
			if n.mouse_filter == Control.MOUSE_FILTER_STOP:
				blocks.append([order, r, n])
			var kind := ""
			if n is BaseButton:
				kind = "button"
			elif n is Slider:
				kind = "slider"
			elif n is LineEdit or n is TextEdit:
				kind = "field"
			elif n is Label or n is RichTextLabel:
				kind = "text"
			if kind == "" or n.modulate.a < 0.1:
				continue
			var text: String = n.get_parsed_text() if n is RichTextLabel else _text(n)
			text = " ".join(text.split("\n", false)).strip_edges().left(160)
			var tip: String = str(n.tooltip_text).split("\n")[0].left(80)
			if text == "" and (kind == "text" or tip == ""):
				if kind == "text":
					continue
				text = str(n.name) if not str(n.name).begins_with("@") else "(picture)"
			found.append([order, n, {"kind": kind, "text": text, "tip": tip,
				"x": r.position.x / px.x, "y": r.position.y / px.y, "w": r.size.x / px.x, "h": r.size.y / px.y,
				"off": kind == "button" and n.disabled, "on": kind == "button" and n.toggle_mode and n.button_pressed}, r.get_center()])
		var out: Array = []
		for f in found:
			var under := false
			for b in blocks:
				if b[0] > f[0] and b[1].has_point(f[3]) and not f[1].is_ancestor_of(b[2]):
					under = true
					break
			if not under:
				out.append(f[2])
			if out.size() >= 90:
				break
		return out

	func _seen_rect(c: Control, screen: Rect2) -> Rect2:
		var xf := tree.root.get_final_transform()
		var r: Rect2 = (xf * (c.get_global_transform_with_canvas() * Rect2(Vector2.ZERO, c.size))).intersection(screen)
		var p := c.get_parent()
		while p is Control:
			if p.clip_contents:
				r = r.intersection(xf * (p.get_global_transform_with_canvas() * Rect2(Vector2.ZERO, p.size)))
			p = p.get_parent()
		return r

	func _texts(items: Array) -> Dictionary:
		var out := {}
		for i in items:
			out[i.text + (" (off)" if i.off else "") + (" (chosen)" if i.on else "")] = true
		return out

	## Buttons by their words; numbers in them change all the time.
	func _button_set(items: Array) -> Dictionary:
		var re := RegEx.create_from_string("[0-9.,%+-]+")
		var out := {"": true}
		for i in items:
			if i.kind == "button" and not i.off:
				out[re.sub(i.text, "#", true)] = true
		return out

	func _changes(a: Dictionary, b: Dictionary) -> Dictionary:
		return {"new": b.keys().filter(func(k): return not a.has(k)).slice(0, 8), "gone": a.keys().filter(func(k): return not b.has(k)).slice(0, 8)}

	func run_user(src: String) -> Dictionary:
		var s: GDScript
		if src == "" and str(cfg.get("file", "")) != "":
			if cfg.get("optional", false) and not ResourceLoader.exists(str(cfg.file)):
				return {"skipped": true}
			s = load(str(cfg.file))
		else:
			s = GDScript.new()
			s.source_code = src
			if s.reload() != OK:
				return {"error": "the playtest script has a mistake in it; check it with the validate tool (source)"}
		if s == null:
			return {"error": "could not load " + str(cfg.get("file", ""))}
		var o = s.new()
		if o == null or not o.has_method("play"):
			return {"error": "a playtest script needs func play(bot)"}
		await o.play(self)
		return {"done": true}
