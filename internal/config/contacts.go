package config

import (
	"maps"
	"slices"
)

type ContactRole string

const (
	Primary    ContactRole = "primary"
	Billing    ContactRole = "billing"
	Security   ContactRole = "security"
	Operations ContactRole = "operations"
)

func ContactRoles() [4]ContactRole {
	return [4]ContactRole{Primary, Billing, Security, Operations}
}

// ContactFields stores a complete contact using the contract's dotted field names.
type ContactFields map[string]string

type ContactDeclaration struct {
	Field string `json:"field"`
	File  string `json:"file"`
	Line  int    `json:"line"`
}

type ContactSelection struct {
	Declaration ContactDeclaration  `json:"declaration"`
	Record      *ContactDeclaration `json:"named_record,omitempty"`
	OptOut      bool                `json:"opt_out,omitempty"`
	Fields      ContactFields       `json:"-"`
}

type ContactScope map[ContactRole]ContactSelection

type ContactPolicy struct {
	// Keys use normalized HCL paths, including organization and OU names.
	Scopes  map[string]ContactScope
	Inherit map[string]ContactDeclaration
}

func (d *declaration) contactPolicy() (ContactPolicy, error) {
	p := ContactPolicy{Scopes: map[string]ContactScope{}, Inherit: map[string]ContactDeclaration{}}
	var walk func(string, map[string]any) error
	walk = func(path string, attrs map[string]any) error {
		if _, exists := p.Scopes[path]; exists {
			return d.problem(path, "ambiguous contact declaration path")
		}
		scope, err := d.contactScope(path, attrs)
		if err != nil {
			return err
		}
		p.Scopes[path] = scope
		if attrs["contacts"] == "inherit" {
			p.Inherit[path] = d.contactLocation(path + ".contacts")
		}
		children, _ := attrs["ou"].(map[string]any)
		for _, name := range slices.Sorted(maps.Keys(children)) {
			if err := walk(path+".ou."+name, children[name].(map[string]any)); err != nil {
				return err
			}
		}
		return nil
	}
	for _, block := range []string{"account", "organization"} {
		entries, _ := d.data[block].(map[string]any)
		for _, name := range slices.Sorted(maps.Keys(entries)) {
			if err := walk(block+"."+name, entries[name].(map[string]any)); err != nil {
				return ContactPolicy{}, err
			}
		}
	}
	return p, nil
}

func (d *declaration) contactScope(path string, attrs map[string]any) (ContactScope, error) {
	scope := ContactScope{}
	alternates, _ := attrs["contacts"].(map[string]any)
	optOut, _ := attrs["unmanaged_contacts"].([]any)
	for _, role := range ContactRoles() {
		field, selected := path+".contacts."+string(role), alternates[string(role)]
		if role == Primary {
			field, selected = path+".primary_contact", attrs["primary_contact"]
		}
		switch {
		case attrs["contacts"] == "unmanaged":
			scope[role] = ContactSelection{Declaration: d.contactLocation(path + ".contacts"), OptOut: true}
		case slices.Contains(optOut, any(string(role))):
			scope[role] = ContactSelection{Declaration: d.contactLocation(path + ".unmanaged_contacts"), OptOut: true}
		case selected != nil:
			selection, err := d.contactSelection(field, role, selected)
			if err != nil {
				return nil, err
			}
			scope[role] = selection
		}
	}
	return scope, nil
}

func (d *declaration) contactSelection(field string, role ContactRole, value any) (ContactSelection, error) {
	selection := ContactSelection{Declaration: d.contactLocation(field), Fields: ContactFields{}}
	if label, named := value.(string); named {
		kind := "alternate_contact"
		if role == Primary {
			kind = "primary_contact"
		}
		entries, _ := d.data[kind].(map[string]any)
		value = entries[label]
		if value == nil {
			return ContactSelection{}, d.problem(field, "unknown %s label %q", kind, label)
		}
		record := d.contactLocation(kind + "." + label)
		selection.Record = &record
	}
	for name, val := range value.(map[string]any) {
		if name == "address" {
			for addressField, addressValue := range val.(map[string]any) {
				selection.Fields["address."+addressField] = addressValue.(string)
			}
		} else {
			selection.Fields[name] = val.(string)
		}
	}
	return selection, nil
}

func (d *declaration) contactLocation(field string) ContactDeclaration {
	r := d.positions[field]
	return ContactDeclaration{Field: field, File: r.Filename, Line: r.Start.Line}
}
