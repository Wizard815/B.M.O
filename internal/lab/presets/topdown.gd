extends RefCounted
## Preset: top-down. Walks a square and checks the player comes back near
## the start, then tries the usual action buttons.

func play(bot) -> void:
	var p = bot.player()
	if p == null:
		bot.note("other", "top-down test: no player found (put it in the \"player\" group)")
		return
	var start: Vector2 = p.global_position
	for dir in [["move_right", "ui_right", "Right"], ["move_down", "ui_down", "Down"], ["move_left", "ui_left", "Left"], ["move_up", "ui_up", "Up"]]:
		var key := _first(dir)
		await bot.hold(key, 0.5)
		if not is_instance_valid(p):
			bot.note("too_hard", "the player died walking around the start")
			return
	var off: float = (p.global_position - start).length()
	if off > 120:
		bot.note("glitch", "walking a square (right, down, left, up) ended %.0f px from the start; something pushed or stopped the player" % off)
	for a in ["attack", "interact", "use", "dash", "shoot", "fire"]:
		if InputMap.has_action(a):
			await bot.press(a)
			await bot.wait(0.3)


func _first(names: Array) -> String:
	for n in names:
		if InputMap.has_action(n):
			return n
	return names[names.size() - 1]
