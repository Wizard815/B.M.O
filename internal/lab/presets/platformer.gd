extends RefCounted
## Preset: side-view platformer. Checks that jumping lifts the player,
## that running right makes progress, and that the player lands again.

func play(bot) -> void:
	var p = bot.player()
	if p == null:
		bot.note("other", "platformer test: no player found (put it in the \"player\" group)")
		return
	var jump := _first(["jump", "ui_accept", "Space", "W", "Up"])
	var y0: float = p.global_position.y
	bot.send(jump, true)
	var top := y0
	for i in 12:
		await bot.wait(0.05)
		if not is_instance_valid(p):
			return
		top = min(top, p.global_position.y)
	bot.send(jump, false)
	if y0 - top < 2:
		bot.note("control", "pressing %s doesn't make the player jump" % jump)
	await bot.wait(1.0)
	if is_instance_valid(p) and abs(p.global_position.y - y0) > 200:
		bot.note("glitch", "after one jump the player didn't land back near where it started (%.0f px away)" % abs(p.global_position.y - y0))
	if not is_instance_valid(p):
		return
	# Run right for three seconds, jumping now and then.
	var x0: float = p.global_position.x
	var right := _first(["move_right", "right", "ui_right", "Right", "D"])
	bot.send(right, true)
	for i in 6:
		await bot.wait(0.5)
		if i % 2 == 1:
			await bot.press(jump)
	bot.send(right, false)
	if is_instance_valid(p) and p.global_position.x - x0 < 30:
		bot.note("cramped", "running right for 3 s (jumping now and then) only got %.0f px; something blocks the way at the start" % (p.global_position.x - x0))


func _first(names: Array) -> String:
	for n in names:
		if InputMap.has_action(n):
			return n
	return names[names.size() - 1]
