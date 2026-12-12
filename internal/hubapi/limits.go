package hubapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
)

// MaxAgentsPerBrokerLimit is scion's per-runtime-broker cap on live agents
// (store.LimitMaxAgentsPerBroker), a system limit definition the hub seeds.
const MaxAgentsPerBrokerLimit = "max_agents_per_broker"

// ErrNoLimits means the hub has no limits admin route (HTTP 404): a scion
// that predates limit definitions.
var ErrNoLimits = errors.New("the hub has no limits admin route")

const adminLimitsPath = "/api/v1/admin/limits"

// LimitDefinition is one row of scion's admin limits view. DefaultValue 0 is
// unlimited.
type LimitDefinition struct {
	ID           string `json:"id"`
	Name         string `json:"name"`
	ResourceType string `json:"resourceType"`
	Unit         string `json:"unit"`
	Description  string `json:"description"`
	DefaultValue *int64 `json:"defaultValue"`
}

// RaiseLimitDefault raises the hub-wide default of the system limit name
// from exactly from to to, as lever-admin (quota.update), and reports the
// value the hub holds afterwards. Any other stored value is left alone: 0
// (unlimited) and a value an admin chose are theirs. scion seeds a limit
// insert-only, so a hub first seeded by an older scion keeps that scion's
// default across upgrades; this is scion's supported path to move it
// (pkg/hub/handlers_quota.go updateLimitDefinition).
func (c *Client) RaiseLimitDefault(ctx context.Context, name string, from, to int64) (int64, error) {
	status, body, err := c.do(ctx, http.MethodGet, adminLimitsPath)
	if err != nil {
		return 0, err
	}
	if status == http.StatusNotFound {
		return 0, ErrNoLimits
	}
	if status < 200 || status > 299 {
		return 0, &APIError{Status: status, Msg: fmt.Sprintf("GET %s: HTTP %d: %s", adminLimitsPath, status, snippet(body))}
	}
	var list struct {
		Items []LimitDefinition `json:"items"`
	}
	if err := json.Unmarshal(body, &list); err != nil || list.Items == nil {
		return 0, &APIError{Msg: fmt.Sprintf("GET %s: the response lacks items; the hub API changed shape", adminLimitsPath)}
	}
	var def *LimitDefinition
	for i := range list.Items {
		if list.Items[i].Name == name {
			if def != nil {
				return 0, &APIError{Msg: fmt.Sprintf("GET %s: the hub lists %s twice", adminLimitsPath, name)}
			}
			def = &list.Items[i]
		}
	}
	if def == nil || def.ID == "" || def.DefaultValue == nil {
		return 0, &APIError{Msg: fmt.Sprintf("GET %s: the hub lists no %s with an id and a defaultValue", adminLimitsPath, name)}
	}
	if *def.DefaultValue != from {
		return *def.DefaultValue, nil
	}
	in, err := json.Marshal(struct {
		Name         string `json:"name"`
		ResourceType string `json:"resourceType"`
		Unit         string `json:"unit"`
		Description  string `json:"description"`
		DefaultValue int64  `json:"defaultValue"`
	}{def.Name, def.ResourceType, def.Unit, def.Description, to})
	if err != nil {
		return 0, fmt.Errorf("hubapi: encoding the %s limit: %w", name, err)
	}
	path := adminLimitsPath + "/" + url.PathEscape(def.ID)
	status, body, err = c.doBody(ctx, http.MethodPut, path, in)
	if err != nil {
		return 0, err
	}
	if status < 200 || status > 299 {
		return 0, &APIError{Status: status, Msg: fmt.Sprintf("PUT %s: HTTP %d: %s", adminLimitsPath+"/<id>", status, snippet(body))}
	}
	var got LimitDefinition
	if err := json.Unmarshal(body, &got); err != nil || got.DefaultValue == nil || *got.DefaultValue != to {
		return 0, &APIError{Msg: fmt.Sprintf("PUT %s: the hub did not answer with defaultValue %d", adminLimitsPath+"/<id>", to)}
	}
	return to, nil
}
