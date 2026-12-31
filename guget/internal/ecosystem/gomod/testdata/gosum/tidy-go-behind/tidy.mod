module example.com/m

go 1.23

require (
	example.com/a v1.3.0
	example.com/c v1.1.0
)

require example.com/b v1.0.0 // indirect
