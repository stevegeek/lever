package host

import (
	"slices"
	"strings"

	"github.com/stevegeek/lever/internal/broker"
	"github.com/stevegeek/lever/internal/brokerctl"
	"github.com/stevegeek/lever/internal/config"
	"github.com/stevegeek/lever/internal/state"
)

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
