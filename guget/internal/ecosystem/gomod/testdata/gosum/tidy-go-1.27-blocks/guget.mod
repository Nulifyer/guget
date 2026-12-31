module example.com/m

go 1.27

require (
	// first
	example.com/a v1.0.0
	example.com/c v1.0.0 // why c
	example.com/p v1.1.0
)

require (
	example.com/b v1.0.0 // indirect
	example.com/q v1.1.0 // indirect; kept
	example.com/r v1.1.0 // indirect
)
