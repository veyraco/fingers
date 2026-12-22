package toolcall

import "github.com/veyraco/fingers/toolcall/schema"

// repair brings the odd forms in which models send the arguments of a tool to the form of its schema, before they are
// validated (GR625). It is one table by tool name, and edit is its one entry. The tool host gets the repaired form only.
func repair(tool string, args *schema.Object) *schema.Object {
	switch tool {
	case "edit":
		return repairEdit(args)
	}
	return args
}

// repairEdit knows three forms: edits as a JSON string, one edit in place of the list, and oldText and newText beside
// the list.
func repairEdit(args *schema.Object) *schema.Object {
	edits, _ := args.Get("edits")
	if src, ok := edits.(string); ok {
		if v, err := schema.Parse([]byte(src)); err == nil {
			if _, isList := v.(*schema.Array); isList || isEdit(v) {
				edits = v
			}
		}
	}
	if isEdit(edits) {
		edits = schema.NewArray(edits)
	}
	if given, ok := args.Get("edits"); ok && given != edits {
		args = args.With("edits", edits)
	}
	if !isEdit(args) {
		return args
	}
	var list []schema.Value
	if a, ok := edits.(*schema.Array); ok {
		list = append(list, a.Items()...)
	}
	oldText, _ := args.Get("oldText")
	newText, _ := args.Get("newText")
	list = append(list, schema.NewObject([]string{"oldText", "newText"}, []schema.Value{oldText, newText}))
	return args.Without("oldText", "newText").With("edits", schema.NewArray(list...))
}

// isEdit reports whether v is an object whose oldText and newText are texts.
func isEdit(v schema.Value) bool {
	o, ok := v.(*schema.Object)
	if !ok {
		return false
	}
	oldText, _ := o.Get("oldText")
	newText, _ := o.Get("newText")
	_, isOld := oldText.(string)
	_, isNew := newText.(string)
	return isOld && isNew
}
