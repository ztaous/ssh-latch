module ssh-latch.local/integration

go 1.26.0

require (
	golang.org/x/crypto v0.62.0
	ssh-latch.local v0.0.0
)

require golang.org/x/sys v0.51.0 // indirect

replace ssh-latch.local => ..
