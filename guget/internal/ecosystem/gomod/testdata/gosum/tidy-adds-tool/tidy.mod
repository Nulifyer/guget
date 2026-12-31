module example.com/m

go 1.24

require (
	example.com/a v1.1.0
	example.com/e v1.0.0
)

require (
	example.com/b v1.0.0 // indirect
	example.com/c v1.1.0 // indirect
)

tool example.com/c/cmd/ctool
