package main

import (
	"fmt"

	"github.com/google/uuid"
	"github.com/spf13/cobra"
	"golang.org/x/text/language"
)

func main() {
	cmd := &cobra.Command{Use: "bench", Run: func(*cobra.Command, []string) {
		fmt.Println(uuid.New(), language.English)
	}}
	cmd.Execute()
}
