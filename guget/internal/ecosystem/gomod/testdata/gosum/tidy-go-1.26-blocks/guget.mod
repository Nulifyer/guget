module example.com/m

go 1.26

// first
require example.com/a v1.0.0

require (
	example.com/b v1.0.0 // indirect
	example.com/c v1.0.0 // why c
)

require (
	example.com/p v1.1.0
	example.com/q v1.1.0 // indirect; kept
)

require example.com/r v1.1.0 // indirect
