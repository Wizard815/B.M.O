extends Node2D

const SPEED := 320.0

var score := 0

@onready var player: ColorRect = $Player
@onready var boxes: Node2D = $Boxes
@onready var score_label: Label = $UI/Score


func _ready() -> void:
	$UI/Spawn.pressed.connect(_spawn)
	$UI/Clear.pressed.connect(_clear)
	print("BMO demo ready")


func _process(delta: float) -> void:
	var dir := Vector2(
		Input.get_axis("ui_left", "ui_right"),
		Input.get_axis("ui_up", "ui_down")
	)
	if dir != Vector2.ZERO:
		player.position += dir.normalized() * SPEED * delta
		player.position = player.position.clamp(Vector2.ZERO, Vector2(920, 500))
		score += 1
		score_label.text = "Score: %d" % score
	for box in boxes.get_children():
		box.rotation += delta * 2.0


func _spawn() -> void:
	for i in 500:
		var box := Polygon2D.new()
		box.polygon = PackedVector2Array([Vector2(-6, -6), Vector2(6, -6), Vector2(6, 6), Vector2(-6, 6)])
		box.color = Color.from_hsv(randf(), 0.6, 0.9)
		box.position = Vector2(randf_range(0, 960), randf_range(100, 540))
		boxes.add_child(box)
	print("spawned 500 boxes, total %d" % boxes.get_child_count())


func _clear() -> void:
	for box in boxes.get_children():
		box.queue_free()
	print("cleared boxes")
