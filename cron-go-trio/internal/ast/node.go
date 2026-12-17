package ast

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strings"
)

// marshalNoEscape encodes like encoding/json without HTML escaping, so the
// bytes match JSON.stringify for the same strings.
func marshalNoEscape(v any) ([]byte, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return nil, err
	}
	return bytes.TrimRight(buf.Bytes(), "\n"), nil
}

// NodeType names a node exactly like the TS discriminant.
type NodeType string

const (
	NodeRoot         NodeType = "root"
	NodeSetVar       NodeType = "setVar"
	NodeGetVar       NodeType = "getVar"
	NodeDeleteVar    NodeType = "deleteVar"
	NodeFunction     NodeType = "function"
	NodeLiteral      NodeType = "literal"
	NodeCustom       NodeType = "custom"
	NodeExists       NodeType = "exists"
	NodeBinary       NodeType = "binary"
	NodeUnary        NodeType = "unary"
	NodeTernary      NodeType = "ternary"
	NodeTemplate     NodeType = "template"
	NodeArrayLiteral NodeType = "arrayLiteral"
	NodeCommandRef   NodeType = "commandRef"
	NodeLoopVar      NodeType = "loopVar"
	NodeLoopAssign   NodeType = "loopAssign"
	NodeForLoop      NodeType = "forLoop"
)

// Storage is where a variable lives.
type Storage string

const (
	StorageMemory    Storage = "memory"
	StorageCache     Storage = "cache"
	StorageCacheUser Storage = "cacheUser"
	StorageDB        Storage = "db"
	StorageDBUser    Storage = "dbUser"
)

// AccessorType selects part of an array variable.
type AccessorType string

const (
	AccessArray    AccessorType = "array"
	AccessIndex    AccessorType = "index"
	AccessRandom   AccessorType = "random"
	AccessLength   AccessorType = "length"
	AccessAppend   AccessorType = "append"
	AccessSetIndex AccessorType = "setIndex"
	AccessRemove   AccessorType = "remove"
	AccessClear    AccessorType = "clear"
)

// Accessor is an array accessor; Index is set for index, setIndex and remove.
type Accessor struct {
	Type  AccessorType
	Index *Node
}

// Segment is one piece of a quoted template: text, or an expression node.
type Segment struct {
	Text string
	Expr *Node // nil for text segments
}

// Node is one AST node. Only the fields of its Type are meaningful; JSON
// encoding writes exactly the TS shape so timer jobs cross languages.
type Node struct {
	Type NodeType

	Children []*Node // root

	Name         string // setVar, getVar, exists, deleteVar (raw, with prefix), function, loopVar, loopAssign
	Storage      Storage
	Value        *Node // setVar value, loopAssign value
	Accessor     *Accessor
	UserSelector *Node

	Args        []*Node // function, commandRef
	CommandName string  // commandRef

	Operator  string // binary, unary, loopAssign
	Left      *Node
	Right     *Node
	Argument  *Node
	Test      *Node
	Then      *Node // ternary consequent
	Else      *Node // ternary alternate
	Segments  []Segment
	Literal   string // literal value
	Items     []*Node
	LoopVar   string
	Mode      string // range | foreach
	Init      *Node
	Condition *Node
	Update    *Node
	Iterable  *Node
	Body      []*Node

	CustomType string
	Data       json.RawMessage
}

// Lit builds a literal node.
func Lit(value string) *Node { return &Node{Type: NodeLiteral, Literal: value} }

// Root builds a root node.
func Root(children ...*Node) *Node {
	if children == nil {
		children = []*Node{}
	}
	return &Node{Type: NodeRoot, Children: children}
}

func isEmptyLiteral(n *Node) bool { return n != nil && n.Type == NodeLiteral && n.Literal == "" }

type jsonField struct {
	key   string
	value any
}

type orderedObject []jsonField

func (o orderedObject) MarshalJSON() ([]byte, error) {
	var b strings.Builder
	b.WriteByte('{')
	for i, f := range o {
		if i > 0 {
			b.WriteByte(',')
		}
		writeJSONString(&b, f.key)
		b.WriteByte(':')
		raw, err := marshalNoEscape(f.value)
		if err != nil {
			return nil, err
		}
		b.Write(raw)
	}
	b.WriteByte('}')
	return []byte(b.String()), nil
}

// MarshalJSON writes the TS node shape with TS key order.
func (a *Accessor) MarshalJSON() ([]byte, error) {
	o := orderedObject{{"type", a.Type}}
	if a.Index != nil {
		o = append(o, jsonField{"index", a.Index})
	}
	return o.MarshalJSON()
}

// UnmarshalJSON reads the TS accessor shape.
func (a *Accessor) UnmarshalJSON(data []byte) error {
	var raw struct {
		Type  AccessorType `json:"type"`
		Index *Node        `json:"index"`
	}
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}
	switch raw.Type {
	case AccessArray, AccessRandom, AccessLength, AccessAppend, AccessClear:
	case AccessIndex, AccessSetIndex, AccessRemove:
		if raw.Index == nil {
			return fmt.Errorf("ast: accessor %q without index", raw.Type)
		}
	default:
		return fmt.Errorf("ast: unknown accessor %q", raw.Type)
	}
	a.Type, a.Index = raw.Type, raw.Index
	return nil
}

func nodes(list []*Node) []*Node {
	if list == nil {
		return []*Node{}
	}
	return list
}

// MarshalJSON writes the TS node shape.
func (n *Node) MarshalJSON() ([]byte, error) {
	o := orderedObject{{"type", n.Type}}
	add := func(key string, value any) { o = append(o, jsonField{key, value}) }
	varFields := func(withValue bool) {
		add("name", n.Name)
		add("storage", n.Storage)
		if withValue {
			add("value", n.Value)
		}
		if n.Accessor != nil {
			add("accessor", n.Accessor)
		}
		if n.UserSelector != nil {
			add("userSelector", n.UserSelector)
		}
	}
	switch n.Type {
	case NodeRoot:
		add("children", nodes(n.Children))
	case NodeSetVar:
		varFields(true)
	case NodeGetVar, NodeExists, NodeDeleteVar:
		varFields(false)
	case NodeFunction:
		add("name", n.Name)
		add("args", nodes(n.Args))
	case NodeLiteral:
		add("value", n.Literal)
	case NodeBinary:
		add("operator", n.Operator)
		add("left", n.Left)
		add("right", n.Right)
	case NodeUnary:
		add("operator", n.Operator)
		add("argument", n.Argument)
	case NodeTernary:
		add("test", n.Test)
		add("consequent", n.Then)
		add("alternate", n.Else)
	case NodeTemplate:
		segs := make([]orderedObject, len(n.Segments))
		for i, s := range n.Segments {
			if s.Expr != nil {
				segs[i] = orderedObject{{"type", "expr"}, {"node", s.Expr}}
			} else {
				segs[i] = orderedObject{{"type", "text"}, {"value", s.Text}}
			}
		}
		add("segments", segs)
	case NodeArrayLiteral:
		add("items", nodes(n.Items))
		if n.Accessor != nil {
			add("accessor", n.Accessor)
		}
	case NodeCommandRef:
		add("commandName", n.CommandName)
		add("args", nodes(n.Args))
	case NodeLoopVar:
		add("name", n.Name)
	case NodeLoopAssign:
		add("name", n.Name)
		add("operator", n.Operator)
		if n.Value != nil {
			add("value", n.Value)
		}
	case NodeForLoop:
		add("loopVar", n.LoopVar)
		add("mode", n.Mode)
		for _, f := range []struct {
			key  string
			node *Node
		}{{"init", n.Init}, {"condition", n.Condition}, {"update", n.Update}, {"iterable", n.Iterable}} {
			if f.node != nil {
				add(f.key, f.node)
			}
		}
		add("body", nodes(n.Body))
	case NodeCustom:
		add("customType", n.CustomType)
		data := n.Data
		if len(data) == 0 {
			data = json.RawMessage("null")
		}
		add("data", data)
	default:
		return nil, fmt.Errorf("ast: cannot encode node type %q", n.Type)
	}
	return o.MarshalJSON()
}

type nodeWire struct {
	Type         NodeType          `json:"type"`
	Children     []*Node           `json:"children"`
	Name         string            `json:"name"`
	Storage      Storage           `json:"storage"`
	Value        json.RawMessage   `json:"value"`
	Accessor     *Accessor         `json:"accessor"`
	UserSelector *Node             `json:"userSelector"`
	Args         []*Node           `json:"args"`
	CommandName  string            `json:"commandName"`
	Operator     string            `json:"operator"`
	Left         *Node             `json:"left"`
	Right        *Node             `json:"right"`
	Argument     *Node             `json:"argument"`
	Test         *Node             `json:"test"`
	Consequent   *Node             `json:"consequent"`
	Alternate    *Node             `json:"alternate"`
	Segments     []json.RawMessage `json:"segments"`
	Items        []*Node           `json:"items"`
	LoopVar      string            `json:"loopVar"`
	Mode         string            `json:"mode"`
	Init         *Node             `json:"init"`
	Condition    *Node             `json:"condition"`
	Update       *Node             `json:"update"`
	Iterable     *Node             `json:"iterable"`
	Body         []*Node           `json:"body"`
	CustomType   string            `json:"customType"`
	Data         json.RawMessage   `json:"data"`
}

func requireNodes(t NodeType, list ...*Node) error {
	for _, n := range list {
		if n == nil {
			return fmt.Errorf("ast: %s node is missing a child", t)
		}
	}
	return nil
}

// UnmarshalJSON reads the TS node shape and rejects malformed nodes.
func (n *Node) UnmarshalJSON(data []byte) error {
	var w nodeWire
	if err := json.Unmarshal(data, &w); err != nil {
		return err
	}
	out := Node{Type: w.Type}
	switch w.Type {
	case NodeRoot:
		out.Children = nodes(w.Children)
	case NodeSetVar, NodeGetVar, NodeExists, NodeDeleteVar:
		switch w.Storage {
		case StorageMemory, StorageCache, StorageCacheUser, StorageDB, StorageDBUser:
		default:
			return fmt.Errorf("ast: unknown storage %q", w.Storage)
		}
		out.Name, out.Storage, out.Accessor, out.UserSelector = w.Name, w.Storage, w.Accessor, w.UserSelector
		if w.Type == NodeSetVar {
			var value Node
			if len(w.Value) == 0 {
				return fmt.Errorf("ast: setVar without value")
			}
			if err := json.Unmarshal(w.Value, &value); err != nil {
				return err
			}
			out.Value = &value
		}
	case NodeFunction:
		out.Name, out.Args = w.Name, nodes(w.Args)
	case NodeLiteral:
		if len(w.Value) > 0 {
			if err := json.Unmarshal(w.Value, &out.Literal); err != nil {
				return fmt.Errorf("ast: literal value: %w", err)
			}
		}
	case NodeBinary:
		out.Operator, out.Left, out.Right = w.Operator, w.Left, w.Right
		if err := requireNodes(w.Type, w.Left, w.Right); err != nil {
			return err
		}
	case NodeUnary:
		out.Operator, out.Argument = w.Operator, w.Argument
		if err := requireNodes(w.Type, w.Argument); err != nil {
			return err
		}
	case NodeTernary:
		out.Test, out.Then, out.Else = w.Test, w.Consequent, w.Alternate
		if err := requireNodes(w.Type, w.Test, w.Consequent, w.Alternate); err != nil {
			return err
		}
	case NodeTemplate:
		for _, raw := range w.Segments {
			var seg struct {
				Type  string `json:"type"`
				Value string `json:"value"`
				Node  *Node  `json:"node"`
			}
			if err := json.Unmarshal(raw, &seg); err != nil {
				return err
			}
			if seg.Type == "expr" {
				if seg.Node == nil {
					return fmt.Errorf("ast: template expr without node")
				}
				out.Segments = append(out.Segments, Segment{Expr: seg.Node})
			} else {
				out.Segments = append(out.Segments, Segment{Text: seg.Value})
			}
		}
	case NodeArrayLiteral:
		out.Items, out.Accessor = nodes(w.Items), w.Accessor
	case NodeCommandRef:
		out.CommandName, out.Args = w.CommandName, nodes(w.Args)
	case NodeLoopVar:
		out.Name = w.Name
	case NodeLoopAssign:
		out.Name, out.Operator = w.Name, w.Operator
		if len(w.Value) > 0 && string(w.Value) != "null" {
			var value Node
			if err := json.Unmarshal(w.Value, &value); err != nil {
				return err
			}
			out.Value = &value
		}
	case NodeForLoop:
		out.LoopVar, out.Mode, out.Body = w.LoopVar, w.Mode, nodes(w.Body)
		out.Init, out.Condition, out.Update, out.Iterable = w.Init, w.Condition, w.Update, w.Iterable
	case NodeCustom:
		out.CustomType, out.Data = w.CustomType, w.Data
	default:
		return fmt.Errorf("ast: unknown node type %q", w.Type)
	}
	*n = out
	return nil
}

// Print renders a node tree for diagnostics, like TS printAst.
func Print(n *Node) string {
	var b strings.Builder
	printNode(&b, n, 0)
	return b.String()
}

func printNode(b *strings.Builder, n *Node, indent int) {
	if n == nil {
		return
	}
	p := strings.Repeat("  ", indent)
	line := func(format string, args ...any) { fmt.Fprintf(b, p+format+"\n", args...) }
	switch n.Type {
	case NodeRoot:
		line("ROOT")
		for _, c := range n.Children {
			printNode(b, c, indent+1)
		}
	case NodeSetVar:
		line("SetVar")
		line("  name: %q", n.Name)
		line("  value:")
		printNode(b, n.Value, indent+2)
	case NodeGetVar, NodeExists:
		label := "GetVar"
		if n.Type == NodeExists {
			label = "Exists"
		}
		line("%s(%q)", label, n.Name)
		if n.UserSelector != nil {
			line("  userSelector:")
			printNode(b, n.UserSelector, indent+2)
		}
	case NodeDeleteVar:
		line("DeleteVar(%q)", n.Name)
	case NodeFunction:
		line("Function(%q)", n.Name)
		if len(n.Args) > 0 {
			line("  args:")
			for _, a := range n.Args {
				printNode(b, a, indent+2)
			}
		}
	case NodeBinary:
		line("Binary(%q)", n.Operator)
		line("  left:")
		printNode(b, n.Left, indent+2)
		line("  right:")
		printNode(b, n.Right, indent+2)
	case NodeUnary:
		line("Unary(%q)", n.Operator)
		line("  argument:")
		printNode(b, n.Argument, indent+2)
	case NodeTernary:
		line("Ternary")
		line("  test:")
		printNode(b, n.Test, indent+2)
		line("  consequent:")
		printNode(b, n.Then, indent+2)
		line("  alternate:")
		printNode(b, n.Else, indent+2)
	case NodeTemplate:
		line("Template")
		for _, s := range n.Segments {
			if s.Expr == nil {
				line("  Text: %q", s.Text)
			} else {
				line("  Expr:")
				printNode(b, s.Expr, indent+2)
			}
		}
	case NodeLiteral:
		line("Literal(%q)", n.Literal)
	case NodeArrayLiteral:
		line("ArrayLiteral")
		for _, item := range n.Items {
			printNode(b, item, indent+1)
		}
	case NodeCommandRef:
		line("CommandRef(%q)", n.CommandName)
		for _, a := range n.Args {
			printNode(b, a, indent+1)
		}
	case NodeLoopVar:
		line("LoopVar(\"#%s\")", n.Name)
	case NodeLoopAssign:
		line("LoopAssign(\"#%s\", %q)", n.Name, n.Operator)
		if n.Value != nil {
			line("  value:")
			printNode(b, n.Value, indent+2)
		}
	case NodeForLoop:
		line("ForLoop(\"#%s\", %s)", n.LoopVar, n.Mode)
		for _, f := range []struct {
			label string
			node  *Node
		}{{"init", n.Init}, {"condition", n.Condition}, {"update", n.Update}, {"iterable", n.Iterable}} {
			if f.node != nil {
				line("  %s:", f.label)
				printNode(b, f.node, indent+2)
			}
		}
		line("  body:")
		for _, c := range n.Body {
			printNode(b, c, indent+2)
		}
	case NodeCustom:
		line("Custom(%q)", n.CustomType)
		line("  data: %s", string(n.Data))
	}
}
