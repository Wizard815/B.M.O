extends Node
## B.M.O events: tell B.M.O what happened so it can check the numbers.
## Add as an autoload named Bmo (Project Settings -> Globals -> Autoload,
## path res://bmo/bmo_events.gd). Outside B.M.O these are only log lines.
##
##   Bmo.damage(before, amount, after, max_health)   B.M.O checks the math
##   Bmo.spawn() / Bmo.death("spikes")               died too fast?
##   Bmo.buy("sword", cost, gold_before, gold_after) cost more than you had?
##   Bmo.used("potion", changed)                     used up for nothing?
##   Bmo.opened("the door", "key", has_key)          opened without the key?
##   Bmo.goal("door") when the player reaches it,
##   Bmo.win() when the game counts it               a goal with no win is noted;
##                                                   a level 5 playtest stops at win
##   Bmo.note("glitch", "fell through the floor")    your own check
##   Bmo.tried("big jump") as the player starts it,
##   Bmo.made_it("big jump") when they make it,
##   Bmo.failed("big jump") when they don't           "made it 2 of 14 tries";
##                                                   too hard under the pass rate


func tell(event: Dictionary) -> void:
	print("[bmo] ", JSON.stringify(event))


func damage(before: float, amount: float, after: float, max_value = null, who := "player") -> void:
	var e := {"bmo": "damage", "who": who, "before": before, "amount": amount, "after": after}
	if max_value != null:
		e["max"] = max_value
	tell(e)


func heal(before: float, amount: float, after: float, max_value = null, who := "player") -> void:
	var e := {"bmo": "heal", "who": who, "before": before, "amount": amount, "after": after}
	if max_value != null:
		e["max"] = max_value
	tell(e)


func spawn(who := "player") -> void:
	tell({"bmo": "spawn", "who": who})


func death(by := "", who := "player") -> void:
	tell({"bmo": "death", "who": who, "by": by})


func buy(item: String, cost: float, before: float, after: float) -> void:
	tell({"bmo": "buy", "item": item, "cost": cost, "before": before, "after": after})


func used(item: String, changed: bool) -> void:
	tell({"bmo": "use", "item": item, "changed": changed})


func opened(what: String, needs: String, has: bool) -> void:
	tell({"bmo": "open", "what": what, "needs": needs, "has": has})


func goal(text: String) -> void:
	tell({"bmo": "goal", "text": text})


func win() -> void:
	tell({"bmo": "win"})


func note(kind: String, text: String, where := "") -> void:
	tell({"bmo": "note", "kind": kind, "text": text, "where": where})


## A challenge: a jump, a room, a puzzle, a boss. Call tried() each time the
## player starts it and made_it() when they get through (failed() is optional).
func tried(what: String) -> void:
	tell({"bmo": "try", "what": what})


func made_it(what: String) -> void:
	tell({"bmo": "done", "what": what})


func failed(what: String) -> void:
	tell({"bmo": "fail", "what": what})
