package multica

import "time"

// The states of a step and of a card.
const (
	stepDone    = "done"
	stepTodo    = "todo"
	stepRunning = "running"
	stepFailed  = "failed"
)

// step is the state of a card with its texts.
type step struct {
	Who    string // person or groundcrew
	State  string
	Detail string
	Say    string // what an install agent tells the person
}

// busyError says that a part is in use, or that it changed.
type busyError string

func (e busyError) Error() string { return string(e) }

// logRepeat is the time until the same fault goes to the log again.
const logRepeat = time.Hour
