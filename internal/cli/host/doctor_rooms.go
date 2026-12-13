package host

import (
	"fmt"
	"slices"
	"strings"

	"github.com/stevegeek/lever/internal/broker"
	"github.com/stevegeek/lever/internal/brokerctl"
	"github.com/stevegeek/lever/internal/config"
	"github.com/stevegeek/lever/internal/state"
)

// checkRoomBook reports the room book (the rooms made on the page): how
// many page rooms it holds, a book that is unsafe or does not parse (the
// broker then runs with no page rooms), and, as a warning, each page room
// a room of lever.yaml hides by taking its name (plan 3.9: lever.yaml wins
// a name; the page room comes back when that room is removed).
func checkRoomBook(app *config.App, st state.State) checkResult {
	const name = "room book"
	if inside, what, _ := stateInTree(app, st); inside {
		return checkResult{name, true, "none: " + what + " (no page rooms)", ""}
	}
	names, err := broker.ReadRoomBookNames(st.RoomBook())
	if err != nil {
		return checkResult{name, false, "the room book cannot be read: " + err.Error() + "; the broker runs with no page rooms",
			"make " + st.RoomBook() + " a directory of yours with mode 700 and its book.json mode 600, or move it away to start an empty book"}
	}
	if line := hiddenPageRoomsLine(app, names); line != "" {
		return checkResult{name, true, line, "rename the room in lever.yaml, or leave the page room hidden"}
	}
	return checkResult{name, true, fmt.Sprintf("%d %s", len(names), plural(len(names), "page room", "page rooms")), ""}
}

// hiddenPageRoomsLine is the one line that names the page rooms a room of
// lever.yaml hides, or "".
func hiddenPageRoomsLine(app *config.App, names []string) string {
	var hidden []string
	for _, n := range names {
		if slices.ContainsFunc(app.Rooms, func(r config.Room) bool { return r.Name == n }) {
			hidden = append(hidden, n)
		}
	}
	if len(hidden) == 0 {
		return ""
	}
	return "lever.yaml declares a room with the name of page room " + strings.Join(hidden, ", ") +
		": the page room is hidden (nobody reads or posts in it) until that room leaves lever.yaml"
}

// hiddenPageRoomsNotice is hiddenPageRoomsLine for lever up: "" when there
// is no book, or it cannot be read (doctor says why).
func hiddenPageRoomsNotice(app *config.App, st state.State) string {
	if brokerctl.StateInsideTree(app, st) {
		return ""
	}
	names, err := broker.ReadRoomBookNames(st.RoomBook())
	if err != nil {
		return ""
	}
	if line := hiddenPageRoomsLine(app, names); line != "" {
		return "lever: " + line
	}
	return ""
}
