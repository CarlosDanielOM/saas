package ast

import (
	"encoding/json"
	"fmt"
)

// UnmarshalJSON decodes a RootNode (including timer job bodies) back into
// concrete AST nodes.
func (n *RootNode) UnmarshalJSON(data []byte) error {
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}
	nodeType := ""
	if value, ok := raw["type"]; ok {
		_ = json.Unmarshal(value, &nodeType)
	}
	if nodeType != "" && nodeType != string(NodeRoot) {
		return fmt.Errorf("ast: expected root node, got %s", nodeType)
	}
	var childrenRaw []json.RawMessage
	if value, ok := raw["children"]; ok && len(value) > 0 && string(value) != "null" {
		if err := json.Unmarshal(value, &childrenRaw); err != nil {
			return err
		}
	}
	children := make([]Node, 0, len(childrenRaw))
	for _, childRaw := range childrenRaw {
		child, err := decodeNodeJSON(childRaw)
		if err != nil {
			return err
		}
		if child != nil {
			children = append(children, child)
		}
	}
	n.Type = NodeRoot
	n.Children = children
	return nil
}

func decodeNodeJSON(data json.RawMessage) (Node, error) {
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(data, &raw); err != nil {
		return nil, err
	}
	nodeType := ""
	if value, ok := raw["type"]; ok {
		if err := json.Unmarshal(value, &nodeType); err != nil {
			return nil, err
		}
	}
	switch NodeType(nodeType) {
	case NodeRoot:
		root := &RootNode{}
		if err := json.Unmarshal(data, root); err != nil {
			return nil, err
		}
		return root, nil
	case NodeLiteral:
		var value string
		if rawValue, ok := raw["value"]; ok {
			_ = json.Unmarshal(rawValue, &value)
		}
		return &LiteralNode{Type: NodeLiteral, Value: value}, nil
	case NodeLoopVar:
		var name string
		if rawName, ok := raw["name"]; ok {
			_ = json.Unmarshal(rawName, &name)
		}
		return &LoopVarNode{Type: NodeLoopVar, Name: name}, nil
	case NodeLoopAssign:
		node := &LoopAssignNode{Type: NodeLoopAssign}
		if value, ok := raw["name"]; ok {
			_ = json.Unmarshal(value, &node.Name)
		}
		if value, ok := raw["operator"]; ok {
			_ = json.Unmarshal(value, &node.Operator)
		}
		valueNode, err := decodeOptionalNodeJSON(raw["value"])
		if err != nil {
			return nil, err
		}
		node.Value = valueNode
		return node, nil
	case NodeFunction:
		node := &FunctionNode{Type: NodeFunction}
		if value, ok := raw["name"]; ok {
			_ = json.Unmarshal(value, &node.Name)
		}
		args, err := decodeNodeListJSON(raw["args"])
		if err != nil {
			return nil, err
		}
		node.Args = args
		return node, nil
	case NodeBinary:
		node := &BinaryExpressionNode{Type: NodeBinary}
		if value, ok := raw["operator"]; ok {
			_ = json.Unmarshal(value, &node.Operator)
		}
		left, err := decodeNodeJSON(raw["left"])
		if err != nil {
			return nil, err
		}
		right, err := decodeNodeJSON(raw["right"])
		if err != nil {
			return nil, err
		}
		node.Left, node.Right = left, right
		return node, nil
	case NodeUnary:
		node := &UnaryExpressionNode{Type: NodeUnary}
		if value, ok := raw["operator"]; ok {
			_ = json.Unmarshal(value, &node.Operator)
		}
		argument, err := decodeNodeJSON(raw["argument"])
		if err != nil {
			return nil, err
		}
		node.Argument = argument
		return node, nil
	case NodeTernary:
		node := &TernaryExpressionNode{Type: NodeTernary}
		test, err := decodeNodeJSON(raw["test"])
		if err != nil {
			return nil, err
		}
		consequent, err := decodeNodeJSON(raw["consequent"])
		if err != nil {
			return nil, err
		}
		alternate, err := decodeNodeJSON(raw["alternate"])
		if err != nil {
			return nil, err
		}
		node.Test, node.Consequent, node.Alternate = test, consequent, alternate
		return node, nil
	case NodeTemplate:
		node := &TemplateNode{Type: NodeTemplate}
		var segmentsRaw []map[string]json.RawMessage
		if value, ok := raw["segments"]; ok {
			if err := json.Unmarshal(value, &segmentsRaw); err != nil {
				return nil, err
			}
		}
		node.Segments = make([]TemplateSegment, 0, len(segmentsRaw))
		for _, segmentRaw := range segmentsRaw {
			segmentType := ""
			if value, ok := segmentRaw["type"]; ok {
				_ = json.Unmarshal(value, &segmentType)
			}
			segment := TemplateSegment{Type: segmentType}
			if segmentType == "text" {
				if value, ok := segmentRaw["value"]; ok {
					_ = json.Unmarshal(value, &segment.Value)
				}
			} else if segmentType == "expr" {
				if value, ok := segmentRaw["node"]; ok {
					child, err := decodeNodeJSON(value)
					if err != nil {
						return nil, err
					}
					segment.Node = child
				}
			}
			node.Segments = append(node.Segments, segment)
		}
		return node, nil
	case NodeArrayLiteral:
		node := &ArrayLiteralNode{Type: NodeArrayLiteral}
		items, err := decodeNodeListJSON(raw["items"])
		if err != nil {
			return nil, err
		}
		node.Items = items
		accessor, err := decodeAccessorJSON(raw["accessor"])
		if err != nil {
			return nil, err
		}
		node.Accessor = accessor
		return node, nil
	case NodeGetVar, NodeSetVar, NodeExists, NodeDeleteVar:
		return decodeVariableNodeJSON(NodeType(nodeType), raw)
	case NodeCommandRef:
		node := &CommandRefNode{Type: NodeCommandRef}
		if value, ok := raw["commandName"]; ok {
			_ = json.Unmarshal(value, &node.CommandName)
		}
		args, err := decodeNodeListJSON(raw["args"])
		if err != nil {
			return nil, err
		}
		node.Args = args
		return node, nil
	case NodeForLoop:
		node := &ForLoopNode{Type: NodeForLoop}
		if value, ok := raw["loopVar"]; ok {
			_ = json.Unmarshal(value, &node.LoopVar)
		}
		if value, ok := raw["mode"]; ok {
			_ = json.Unmarshal(value, &node.Mode)
		}
		var err error
		if node.Init, err = decodeOptionalNodeJSON(raw["init"]); err != nil {
			return nil, err
		}
		if node.Condition, err = decodeOptionalNodeJSON(raw["condition"]); err != nil {
			return nil, err
		}
		if node.Update, err = decodeOptionalNodeJSON(raw["update"]); err != nil {
			return nil, err
		}
		if node.Iterable, err = decodeOptionalNodeJSON(raw["iterable"]); err != nil {
			return nil, err
		}
		if node.Body, err = decodeNodeListJSON(raw["body"]); err != nil {
			return nil, err
		}
		return node, nil
	case NodeCustom:
		node := &CustomNode{Type: NodeCustom}
		if value, ok := raw["customType"]; ok {
			_ = json.Unmarshal(value, &node.CustomType)
		}
		if value, ok := raw["data"]; ok {
			_ = json.Unmarshal(value, &node.Data)
		}
		return node, nil
	}
	return nil, fmt.Errorf("ast: unknown node type %q", nodeType)
}

func decodeVariableNodeJSON(nodeType NodeType, raw map[string]json.RawMessage) (Node, error) {
	name, storage := "", VariableStorage(StorageMemory)
	if value, ok := raw["name"]; ok {
		_ = json.Unmarshal(value, &name)
	}
	if value, ok := raw["storage"]; ok {
		var text string
		_ = json.Unmarshal(value, &text)
		if text != "" {
			storage = VariableStorage(text)
		}
	}
	accessor, err := decodeAccessorJSON(raw["accessor"])
	if err != nil {
		return nil, err
	}
	userSelector, err := decodeOptionalNodeJSON(raw["userSelector"])
	if err != nil {
		return nil, err
	}
	switch nodeType {
	case NodeGetVar:
		return &GetVarNode{Type: NodeGetVar, Name: name, Storage: storage, Accessor: accessor, UserSelector: userSelector}, nil
	case NodeSetVar:
		valueNode, err := decodeOptionalNodeJSON(raw["value"])
		if err != nil {
			return nil, err
		}
		return &SetVarNode{Type: NodeSetVar, Name: name, Storage: storage, Value: valueNode, Accessor: accessor, UserSelector: userSelector}, nil
	case NodeExists:
		return &ExistsNode{Type: NodeExists, Name: name, Storage: storage, Accessor: accessor, UserSelector: userSelector}, nil
	case NodeDeleteVar:
		return &DeleteVarNode{Type: NodeDeleteVar, Name: name, Storage: storage, Accessor: accessor, UserSelector: userSelector}, nil
	}
	return nil, fmt.Errorf("ast: unknown variable node type %s", nodeType)
}

func decodeOptionalNodeJSON(raw json.RawMessage) (Node, error) {
	if len(raw) == 0 || string(raw) == "null" {
		return nil, nil
	}
	return decodeNodeJSON(raw)
}

func decodeNodeListJSON(raw json.RawMessage) ([]Node, error) {
	if len(raw) == 0 || string(raw) == "null" {
		return []Node{}, nil
	}
	var itemsRaw []json.RawMessage
	if err := json.Unmarshal(raw, &itemsRaw); err != nil {
		return nil, err
	}
	items := make([]Node, 0, len(itemsRaw))
	for _, itemRaw := range itemsRaw {
		item, err := decodeNodeJSON(itemRaw)
		if err != nil {
			return nil, err
		}
		if item != nil {
			items = append(items, item)
		}
	}
	return items, nil
}

func decodeAccessorJSON(raw json.RawMessage) (*ArrayAccessor, error) {
	if len(raw) == 0 || string(raw) == "null" {
		return nil, nil
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		return nil, err
	}
	accessor := &ArrayAccessor{}
	if value, ok := fields["type"]; ok {
		_ = json.Unmarshal(value, &accessor.Type)
	}
	if value, ok := fields["index"]; ok && len(value) > 0 && string(value) != "null" {
		index, err := decodeNodeJSON(value)
		if err != nil {
			return nil, err
		}
		accessor.Index = index
	}
	return accessor, nil
}
