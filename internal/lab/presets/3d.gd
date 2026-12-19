extends RefCounted
## Preset: 3D / first person. Checks moving forward, that the mouse turns
## the camera, that jumping lifts the player, and that it lands.

func play(bot) -> void:
	var p = bot.player()
	if p == null or not (p is Node3D):
		bot.note("other", "3D test: no 3D player found (put it in the \"player\" group)")
		return
	var start: Vector3 = p.global_position
	await bot.hold(_first(["move_forward", "forward", "ui_up", "W"]), 1.0)
	if not is_instance_valid(p):
		return
	if (p.global_position - start).length() < 0.2:
		bot.note("control", "holding forward (W) for a second didn't move the player")
	var cam: Camera3D = bot.tree.root.get_viewport().get_camera_3d()
	if cam:
		var before: Basis = cam.global_transform.basis
		Input.mouse_mode = Input.MOUSE_MODE_CAPTURED
		var mm := InputEventMouseMotion.new()
		mm.relative = Vector2(200, 0)
		mm.screen_relative = Vector2(200, 0)
		Input.parse_input_event(mm)
		await bot.wait(0.3)
		if cam.global_transform.basis.is_equal_approx(before):
			bot.note("control", "moving the mouse doesn't turn the camera")
	else:
		bot.note("looks_bad", "there is no active 3D camera")
	var y0: float = p.global_position.y
	bot.send(_first(["jump", "ui_accept", "Space"]), true)
	var top := y0
	for i in 12:
		await bot.wait(0.05)
		if is_instance_valid(p):
			top = max(top, p.global_position.y)
	bot.send(_first(["jump", "ui_accept", "Space"]), false)
	if top - y0 < 0.1:
		bot.note("control", "pressing jump doesn't lift the player")
	await bot.wait(1.5)
	if is_instance_valid(p) and p.global_position.y < y0 - 5:
		bot.note("glitch", "after a jump the player kept falling (%.1f m below the start)" % (y0 - p.global_position.y))


func _first(names: Array) -> String:
	for n in names:
		if InputMap.has_action(n):
			return n
	return names[names.size() - 1]
