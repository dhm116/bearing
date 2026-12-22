package openapi

import "bearing.example/adapters/openapi/spec"

// specDoc is the pinned spec, decoded only so the paths it describes can be
// listed. The adapter never needs it to decide what to call.
type specDoc struct{ *spec.Doc }

func parseSpec(raw []byte) (*specDoc, error) {
	d, err := spec.ParseDoc(raw)
	if err != nil {
		return nil, err
	}
	return &specDoc{d}, nil
}

// schemaPaths is every path a schema describes, with "*" for the key of a
// map. Its Label turns a response path into a metric label.
type schemaPaths = spec.Paths

// pathsFor lists the paths the spec describes for an item of the route: its
// view, or else the route's 200 response. A schema the spec lacks describes
// nothing, so every dropped field of the route is "other".
func (d *specDoc) pathsFor(r *route) schemaPaths {
	return d.ItemPaths(r.method, r.path, r.pb.GetView(), r.items.keys())
}

// labels returns the paths the spec describes for the route's items, built on
// first use.
func (a *Adapter) labels(r *route) schemaPaths {
	r.schemaOnce.Do(func() { r.schema = a.spec.pathsFor(r) })
	return r.schema
}
