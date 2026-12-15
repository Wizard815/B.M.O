extends RefCounted
## B.M.O game test template (level 3, and every playtest after that).
## Save as res://bmo/tests/<what_it_checks>.gd in your game. B.M.O runs every
## file there on a fresh start of the game and files a note when an expect
## fails. Nothing here runs outside B.M.O.
##
## The bot:
##   await bot.click("Start")          a button by text, name or path; true if it reacted
##   await bot.click_at(480, 270)       a spot on the screen
##   await bot.press("jump")            tap a key ("Space", "Left", "W") or input action
##   await bot.hold("move_right", 2.0)  hold it for seconds
##   await bot.type_text("Wizard")      type into what has focus
##   await bot.wait(1.0)
##   bot.see("Level 1")                 true if any text on screen contains it
##   bot.node("Goblin")                 a node by name or path (null if none)
##   bot.player()                       the "player" group, or the first CharacterBody
##   bot.fps()  bot.secs()
##   bot.expect(ok, kind, text)         a note when ok is false
##   bot.note(kind, text, where)        a note, always
## Kinds: crash, control, glitch, animation, numbers, too_hard, cramped,
## looks_bad, slow, other. Write the text the way a playtester would say it.


func play(bot) -> void:
	# 1. Get into the game.
	await bot.click("Start")
	await bot.wait(1.0)
	var p = bot.player()
	if p == null:
		bot.note("other", "no player found (put the player node in the \"player\" group)")
		return

	# 2. Something your game promises. Example: a hit takes 10 health.
	var before = p.health
	var goblin = bot.node("Goblin")
	if goblin:
		goblin.attack(p) # call your own game code directly if that's simpler
		await bot.wait(0.2)
		bot.expect(p.health == before - 10, "numbers", "a goblin hit took %d health, not 10" % (before - p.health))

	# 3. Room to move: walk right for 2 s and check it got somewhere.
	var x0 = p.global_position.x
	await bot.hold("move_right", 2.0)
	bot.expect(p.global_position.x - x0 > 100, "cramped", "couldn't walk right from the start")

	# 4. Frame rate in the first room.
	if bot.fps() < 30:
		bot.note("slow", "under 30 FPS in the first room")
