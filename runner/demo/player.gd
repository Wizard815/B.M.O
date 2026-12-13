extends CharacterBody2D
## The platformer demo's player: arrows to run, Space to jump.

const SPEED := 220.0
const JUMP := -420.0
var gravity: float = ProjectSettings.get_setting("physics/2d/default_gravity", 980.0)
var health := 100
var max_health := 100


func _physics_process(delta: float) -> void:
	if not is_on_floor():
		velocity.y += gravity * delta
	if Input.is_action_just_pressed("ui_accept") and is_on_floor():
		velocity.y = JUMP
	velocity.x = Input.get_axis("ui_left", "ui_right") * SPEED
	move_and_slide()
