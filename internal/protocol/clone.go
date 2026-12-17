package protocol

import (
	"github.com/ckyong826/gocode/internal/provider"
	"slices"
)

// CloneMessages detaches message and content slices, preserving nilness.
func CloneMessages(messages []provider.Message) []provider.Message {
	result := slices.Clone(messages)
	for i := range result {
		result[i].Content = slices.Clone(result[i].Content)
	}
	return result
}
