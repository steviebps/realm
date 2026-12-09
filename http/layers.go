package http

import (
	realm "github.com/steviebps/realm/pkg"
	"github.com/steviebps/realm/pkg/storage"
)

// Layer statuses reported by GET /v1/chambers/<path>?inherit=layers.
const (
	// layerOK: the layer's rules hold every flag the chamber defines.
	layerOK = "ok"
	// layerMissing: there is no chamber at the layer's path; it contributes nothing.
	layerMissing = "missing"
	// layerInvalid: the chamber cannot be parsed; error says why.
	layerInvalid = "invalid"
)

// layerView is one chamber in a layers response.
type layerView struct {
	Path   string                 `json:"path"`
	Status string                 `json:"status"`
	Rules  map[string]*realm.Flag `json:"rules,omitempty"`
	Error  string                 `json:"error,omitempty"`
}

// layersResponse is the body of GET /v1/chambers/<path>?inherit=layers: the
// chamber and each parent chamber its inherited view consults, nearest
// first, and which of them serves each flag.
type layersResponse struct {
	// Inheritable reports whether the server applies inheritance.
	Inheritable bool `json:"inheritable"`
	// Layers holds the chamber itself, then each consulted parent, nearest first.
	Layers []layerView `json:"layers"`
	// Sources maps each flag served at the path to the path of the chamber
	// whose definition is served. It is null exactly when Error is set.
	Sources map[string]string `json:"sources"`
	// SealedBy maps each flag a parent seals to the path of the farthest
	// parent that seals it: the chamber cannot define those flags, and its
	// definitions of them are not served. Omitted when nothing is sealed or
	// Error is set.
	SealedBy map[string]string `json:"sealedBy,omitempty"`
	// Hidden maps each sealed flag that the chamber or a parent nearer than
	// its seal defines anyway to those chambers' paths, nearest first: a
	// seal hides their definitions. Omitted when there are none or Error is
	// set.
	Hidden map[string][]string `json:"hidden,omitempty"`
	// Error says why the inherited view cannot be built: the error the
	// inherited GET of the path returns.
	Error string `json:"error,omitempty"`
}

// layersView describes lin for a layers response.
func layersView(lin *storage.Lineage) layersResponse {
	resp := layersResponse{
		Inheritable: lin.Inheritable,
		Layers:      make([]layerView, 0, len(lin.Layers)),
	}
	if res, err := lin.Resolve(); err != nil {
		resp.Error = err.Error()
	} else {
		resp.Sources, resp.SealedBy, resp.Hidden = res.Sources, res.SealedBy, res.Hidden
	}
	for _, l := range lin.Layers {
		v := layerView{Path: l.Path}
		switch {
		case l.Err != nil:
			v.Status, v.Error = layerInvalid, l.Err.Error()
		case l.Chamber == nil:
			v.Status = layerMissing
		default:
			v.Status, v.Rules = layerOK, l.Chamber.Rules
		}
		resp.Layers = append(resp.Layers, v)
	}
	return resp
}
