module example.com/m

go 1.22

require (
	example.com/a v1.0.0
	example.com/f v1.1.0
)

require (
	example.com/b v1.0.0 // indirect
	example.com/x v1.0.0 // indirect
)
