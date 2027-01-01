package hide

import (
	"errors"
	"slices"
	"strings"
)

// Lines between these belong to aimd. Everything else in the file is the user's.
const (
	blockStart = "# >>> aimd files (do not edit by hand)"
	blockEnd   = "# <<< aimd files"
)

var errDamaged = errors.New("aimd's block in it is damaged; delete the lines between and including the aimd markers, then try again")

// splitBlock cuts data around aimd's block. The parts keep their line breaks.
func splitBlock(data string) (before string, entries []string, after string, found bool, err error) {
	const (
		outside = iota
		inside
		done
	)
	state := outside
	for _, line := range strings.SplitAfter(data, "\n") {
		text := strings.TrimRight(line, "\r\n")
		switch {
		case text == blockStart:
			if state != outside {
				return "", nil, "", false, errDamaged
			}
			state = inside
		case text == blockEnd:
			if state != inside {
				return "", nil, "", false, errDamaged
			}
			state = done
		case state == outside:
			before += line
		case state == inside:
			entries = append(entries, text)
		default:
			after += line
		}
	}
	if state == inside {
		return "", nil, "", false, errDamaged
	}
	return before, entries, after, state == done, nil
}

// setBlock returns data with aimd's block holding entries, at the end if there was
// none. Without entries the block is left out.
func setBlock(data string, entries []string) (string, error) {
	before, _, after, _, err := splitBlock(data)
	if err != nil {
		return "", err
	}
	if len(entries) == 0 {
		return before + after, nil
	}
	if before != "" && !strings.HasSuffix(before, "\n") {
		before += "\n"
	}
	lines := slices.Concat([]string{blockStart}, entries, []string{blockEnd})
	return before + strings.Join(lines, "\n") + "\n" + after, nil
}
