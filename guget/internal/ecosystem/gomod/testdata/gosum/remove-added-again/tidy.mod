module example.com/m

go 1.23

require (
	example.com/a v1.0.0
	example.com/t v1.2.0
)

require example.com/b v1.1.0 // indirect
