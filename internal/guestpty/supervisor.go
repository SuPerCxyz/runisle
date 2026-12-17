package guestpty

const (
	SupervisorVersion      = "runisle-envd-supervisor-v2"
	SupervisorMode         = "supervise-v2"
	CancelInput       byte = 0x01
	Cancelled              = 221
	TimedOut               = 222
	Unverified             = 223
	EscapedExit            = 224
)
