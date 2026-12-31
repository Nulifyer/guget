module example.com/m

go 1.22

require (
	example.com/a v1.0.0
	example.com/p v1.1.0
)

require (
	example.com/b v1.0.0 // indirect
	example.com/q v1.1.0 // indirect
	example.com/r v1.1.0 // indirect
)

require example.com/c v1.0.0
