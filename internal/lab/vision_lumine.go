package lab

// Lumine2 on an OpenAI-compatible server (llama.cpp through Argos). These
// follow the official server and client (github.com/LumineResearch/Lumine2),
// which llama.cpp does not do by itself:
//   - frames at 1280x720, the size the model learned from;
//   - temperature 1.0 and top-p 0.99. At llama.cpp's defaults the model
//     picks "press nothing" again and again;
//   - turns with a thought stay in the history; the action frames after the
//     last thought are a separate window;
//   - a thought is forced on the first step, every lumineThinkEvery steps,
//     and when the model has pressed nothing for lumineIdleLimit steps.

const (
	lumineWidth      = 1280
	lumineRounds     = 4  // thought turns kept (the official server keeps 15)
	lumineThinkEvery = 30 // 6 s of game time
	lumineIdleLimit  = 5  // 1 s of game time
)

// lumineEnding is the end of the official thinking-mode prompt: it tells the
// model what the history it receives means.
const lumineEnding = `

**Reasoning history**
Up to <history_rounds> previous reasoning rounds follow in chronological order, from oldest to newest. Each round contains the images, actions, and reasoning from that time. Intermediate frames with actions only and no reasoning are omitted, so these rounds may be separated by multiple frames and do not form a continuous history. Their information may be outdated; use it only as a reference.
The most recent reasoning round represents the current plan; continue following it by default. It is followed by consecutive execution frames spaced 200 ms apart. Use the latest image to assess progress: if the plan remains applicable and is unfinished, continue executing it; if it is complete or the latest observation shows it no longer applies, replan.`

// forceThought says whether this step must start with a thought. A model
// that has stopped pressing keys also loses its idle frames: it copies them.
func (c *visionClient) forceThought() bool {
	if c.gs || c.server == "lumine" || c.mode == "instant" {
		return false
	}
	if c.idle >= lumineIdleLimit {
		c.idle, c.turns = 0, nil
		return true
	}
	return !c.asked || c.sinceThought >= lumineThinkEvery
}

// rememberLumine files the last turn: one with a thought joins the thought
// rounds and ends the action window, another joins the window.
func (c *visionClient) rememberLumine(a VisionAction, reply, thought string) {
	acted := a.DX != 0 || a.DY != 0 || a.Wheel != 0
	for _, ch := range a.Chunks {
		acted = acted || len(ch) > 0
	}
	if acted {
		c.idle = 0
	} else {
		c.idle++
	}
	c.turns = append(c.turns, map[string]any{"role": "assistant", "content": reply})
	if thought != "" {
		c.sinceThought = 0
		c.past = append(c.past, c.turns[len(c.turns)-2:]...)
		if extra := len(c.past) - 2*lumineRounds; extra > 0 {
			c.past = append([]map[string]any(nil), c.past[extra:]...)
		}
		c.turns = nil
		return
	}
	c.sinceThought++
	if len(c.turns)/2 >= c.history {
		c.turns = append([]map[string]any(nil), c.turns[len(c.turns)-2:]...)
	}
}
