package client

import "github.com/ckyong826/gocode/internal/tool"

func loadInstructions(home, root string) (string, error) {
	return tool.LoadInstructions(home, root)
}
