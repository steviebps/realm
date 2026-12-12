package http

import (
	"github.com/steviebps/realm/auth"
	realm "github.com/steviebps/realm/pkg"
	"github.com/steviebps/realm/pkg/storage"
)

// Layer statuses reported by GET /v1/chambers/<path>?inherit=layers.
const (
	// layerOK: the layer's rules hold every flag the chamber defines.
	layerOK = "ok"
	// layerMissing: there is no chamber at the layer's path; it contributes nothing.
	layerMissing = "missing"
	// layerInvalid: the chamber cannot be parsed; error says why, or
	// hiddenLayerError to those who may not read it.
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
	// Error says why the inherited view cannot be built, as far as the
	// caller may be told (see visibleError): what a subtree read says of
	// the path.
	Error string `json:"error,omitempty"`
}

// layersView describes lin for a layers response to p, who may read the
// chamber at its path, and so every layer of it: each parent's flags are
// part of what the chamber is built from. Why a parent cannot be parsed is
// told only if p may read the parent (see mayKnowWhy). viewErr is why the
// inherited view cannot be built, in full, for the server's log.
func layersView(lin *storage.Lineage, p *auth.Principal) (resp layersResponse, viewErr error) {
	resp = layersResponse{
		Inheritable: lin.Inheritable,
		Layers:      make([]layerView, 0, len(lin.Layers)),
	}
	if res, err := lin.Resolve(); err != nil {
		resp.Error, viewErr = visibleError(p, err), err
	} else {
		resp.Sources, resp.SealedBy, resp.Hidden = res.Sources, res.SealedBy, res.Hidden
	}
	for _, l := range lin.Layers {
		v := layerView{Path: l.Path}
		switch {
		case l.Err != nil:
			v.Status, v.Error = layerInvalid, l.Err.Error()
			if !mayKnowWhy(p, l.Err) {
				v.Error = hiddenLayerError
			}
		case l.Chamber == nil:
			v.Status = layerMissing
		default:
			v.Status, v.Rules = layerOK, l.Chamber.Rules
		}
		resp.Layers = append(resp.Layers, v)
	}
	return resp, viewErr
}
