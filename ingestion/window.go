package ingestion

import (
	"unicode/utf8"

	"github.com/vitaliipsl/crappy-memory/source"
)

func (i *Ingestor) splitIntoWindows(chunks, added []source.Chunk) [][]source.Chunk {
	var windows [][]source.Chunk

	start := 0
	for end := 1; end <= len(added); end++ {
		if end == len(added) || !i.fitsOneWindow(chunks, added[start:end+1]) {
			windows = append(windows, added[start:end])
			start = end
		}
	}

	return windows
}

func (i *Ingestor) fitsOneWindow(chunks, window []source.Chunk) bool {
	last := len(window) - 1

	return window[last].Position-window[last-1].Position-1 <= nearbyGap && countCharacters(withContext(chunks, window)) <= i.windowSize
}

func withContext(chunks, window []source.Chunk) []source.Chunk {
	return chunks[max(window[0].Position-1, 0):min(window[len(window)-1].Position+2, len(chunks))]
}

func countCharacters(chunks []source.Chunk) int {
	var total int
	for _, chunk := range chunks {
		total += utf8.RuneCountInString(chunk.Content)
	}

	return total
}
