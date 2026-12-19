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
	# Run right for three seconds, jumping now and then. Watch for the
	# player dropping well below where it stood: a pit, or floor that is
	# drawn but has nothing solid under it.
	var x0: float = p.global_position.x
	var y0b: float = p.global_position.y
	var right := _first(["move_right", "right", "ui_right", "Right", "D"])
	var dropped := false
	bot.send(right, true)
	for i in 30:
		await bot.wait(0.1)
		if not is_instance_valid(p):
			break
		if i % 10 == 5:
			await bot.press(jump)
		if not dropped and p.global_position.y - y0b > 120:
			dropped = true
			var x: float = p.global_position.x
			var what := _drawn_but_not_solid(bot, p, x, y0b)
			if what != "":
				bot.note("glitch", "fell through the floor at x %.0f: %s is drawn there but nothing solid is under it" % [x, what], what)
	bot.send(right, false)
	if is_instance_valid(p) and not dropped and p.global_position.x - x0 < 30:
		bot.note("cramped", "running right for 3 s (jumping now and then) only got %.0f px; something blocks the way at the start" % (p.global_position.x - x0))


## Something visible (a ColorRect, TextureRect, Sprite2D or tile) just under
## where the player stood, with no collision there: floor that looks solid
## but isn't. Full-screen backgrounds don't count.
func _drawn_but_not_solid(bot, p, x: float, y: float) -> String:
	if not (p is CollisionObject2D):
		return ""
	var q := PhysicsRayQueryParameters2D.create(Vector2(x, y), Vector2(x, y + 400), p.collision_mask, [p.get_rid()])
	if not p.get_world_2d().direct_space_state.intersect_ray(q).is_empty():
		return ""
	var vp: Vector2 = bot.tree.root.get_visible_rect().size
	for n in bot._all(bot.tree.root):
		if not (n is CanvasItem) or not n.is_visible_in_tree() or n == p or p.is_ancestor_of(n):
			continue
		for dy in [16.0, 32.0, 48.0, 64.0]:
			var pt := Vector2(x, y + dy)
			if n is ColorRect or n is TextureRect:
				var r: Rect2 = n.get_global_rect()
				if r.size.x * r.size.y < vp.x * vp.y * 0.9 and r.has_point(pt):
					return bot._short(n)
			elif n is Sprite2D:
				var local: Vector2 = n.to_local(pt)
				if n.get_rect().has_point(local):
					return bot._short(n)
			elif n is TileMapLayer:
				if n.get_cell_source_id(n.local_to_map(n.to_local(pt))) != -1:
					return bot._short(n)
	return ""

func _first(names: Array) -> String:
	for n in names:
		if InputMap.has_action(n):
			return n
	return names[names.size() - 1]
