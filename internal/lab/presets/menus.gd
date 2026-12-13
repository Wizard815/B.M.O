extends RefCounted
## Preset: menus and buttons. Opens each screen a button leads to (up to
## six), checks there is a way back (a Back button or Escape), and that
## every screen has something to press or says something.

func play(bot) -> void:
	var seen := {}
	var opened := 0
	for round in 6:
		var buttons: Array = _buttons(bot)
		if buttons.is_empty():
			if _texts(bot).is_empty():
				bot.note("looks_bad", "the screen has nothing on it to read or press")
			return
		var b = null
		for x in buttons:
			var key := str(x.get_path())
			if not seen.has(key) and not _is_quit(x):
				b = x
				break
		if b == null:
			break
		seen[str(b.get_path())] = true
		var label := _label(b)
		var before := _screen(bot)
		await bot.click(str(b.get_path()))
		await bot.wait(0.6)
		var after := _screen(bot)
		if after == before:
			continue
		opened += 1
		# A new screen: is there a way back?
		var back = null
		for x in _buttons(bot):
			var t := _label(x).to_lower()
			if t.contains("back") or t.contains("return") or t.contains("close") or t.contains("cancel") or t.contains("resume") or t == "x":
				back = x
				break
		if back != null:
			await bot.click(str(back.get_path()))
		else:
			await bot.press("Escape")
		await bot.wait(0.6)
		if _screen(bot) == after:
			bot.note("control", "after pressing \"%s\" there is no way back: no Back button, and Escape does nothing" % label)
			return


func _buttons(bot) -> Array:
	var out: Array = []
	for n in bot._all(bot.tree.root):
		if n is BaseButton and n.is_visible_in_tree() and not n.disabled:
			out.append(n)
	return out


func _texts(bot) -> Array:
	var out: Array = []
	for n in bot._all(bot.tree.root):
		if (n is Label or n is RichTextLabel) and n.is_visible_in_tree() and bot._text(n).strip_edges() != "":
			out.append(bot._text(n))
	return out


func _label(b) -> String:
	var t := str(b.get("text")) if b.get("text") != null else ""
	return t if t.strip_edges() != "" else str(b.name)


func _is_quit(b) -> bool:
	var t := _label(b).to_lower()
	return t.contains("quit") or t.contains("exit")


func _screen(bot) -> String:
	var cs = bot.tree.current_scene
	var parts: Array = [cs.scene_file_path if cs else ""]
	for b in _buttons(bot):
		parts.append(str(b.get_path()))
	return "|".join(parts)
