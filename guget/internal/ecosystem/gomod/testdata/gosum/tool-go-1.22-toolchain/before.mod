module example.com/m

go 1.22

toolchain go1.23.4

require example.com/a v1.0.0

require (
	example.com/b v1.0.0 // indirect
	example.com/c v1.0.0 // indirect
)

tool example.com/c/cmd/ctool
