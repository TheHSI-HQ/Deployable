package spec

import (
	"fmt"
	"reflect"
)

// applyTemplates fills each service that says `extends = "x"` from
// [template.x]: scalar keys the service leaves unset are inherited, tables
// (env, systemd) are merged with the service winning, and lists (build,
// pre_start, after) are concatenated, template first, so a service adds its
// own steps after the shared ones. Booleans cannot be switched back to false
// by a service.
func (sp *Spec) applyTemplates() error {
	for name, t := range sp.Templates {
		if !NameRe.MatchString(name) {
			return fmt.Errorf("template name %q must match %s", name, NameRe)
		}
		if t.Name != "" || t.Extends != "" {
			return fmt.Errorf("template %s: name and extends are not allowed in a template", name)
		}
	}
	for i := range sp.Services {
		s := &sp.Services[i]
		if s.Extends == "" {
			continue
		}
		t, ok := sp.Templates[s.Extends]
		if !ok {
			return fmt.Errorf("service %s: extends unknown template %q", s.Name, s.Extends)
		}
		mergeService(s, t)
	}
	return nil
}

func mergeService(dst *Service, tpl Service) {
	dv, tv := reflect.ValueOf(dst).Elem(), reflect.ValueOf(tpl)
	for i := 0; i < dv.NumField(); i++ {
		switch dv.Type().Field(i).Name {
		case "Name", "Extends":
			continue
		}
		d, t := dv.Field(i), tv.Field(i)
		switch d.Kind() {
		case reflect.Map:
			if t.Len() == 0 {
				continue
			}
			m := reflect.MakeMapWithSize(d.Type(), t.Len()+d.Len())
			for _, k := range t.MapKeys() {
				m.SetMapIndex(k, t.MapIndex(k))
			}
			for _, k := range d.MapKeys() {
				m.SetMapIndex(k, d.MapIndex(k))
			}
			d.Set(m)
		case reflect.Slice:
			if t.Len() == 0 {
				continue
			}
			m := reflect.AppendSlice(reflect.AppendSlice(reflect.MakeSlice(d.Type(), 0, t.Len()+d.Len()), t), d)
			if d.Type().Elem().Kind() == reflect.String { // e.g. after: no duplicates
				seen := map[string]bool{}
				u := reflect.MakeSlice(d.Type(), 0, m.Len())
				for j := 0; j < m.Len(); j++ {
					if k := m.Index(j).String(); !seen[k] {
						seen[k] = true
						u = reflect.Append(u, m.Index(j))
					}
				}
				m = u
			}
			d.Set(m)
		default:
			if d.IsZero() {
				d.Set(t)
			}
		}
	}
}
