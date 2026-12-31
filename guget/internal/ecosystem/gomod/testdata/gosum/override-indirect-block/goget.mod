module example.com/m

go 1.22

require (
	example.com/a v1.0.0
	example.com/d v1.1.0
)

require (
	example.com/b v1.0.0 // indirect
	example.com/c v1.0.0 // indirect
	example.com/t v1.1.0 // indirect
)
