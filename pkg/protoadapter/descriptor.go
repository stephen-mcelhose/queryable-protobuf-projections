package protoadapter

import (
	"fmt"
	"os"
	"sort"
	"strings"

	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/descriptorpb"

	"github.com/stephen-mcelhose/queryable-protobuf-projections/pkg/projection"
)

// Complete standard Google Well-Known Types (WKTs) and google.type leaf messages.
var wellKnownLeafMessages = map[string]struct{}{
	// Core timestamp & duration
	".google.protobuf.Timestamp": {},
	".google.protobuf.Duration":  {},

	// Google type extensions
	".google.type.Date":      {},
	".google.type.DateTime":  {},
	".google.type.TimeOfDay": {},
	".google.type.Interval":  {},
	".google.type.LatLng":    {},
	".google.type.Money":     {},

	// Primitive scalar wrappers (treat as atomic nullable scalars)
	".google.protobuf.StringValue": {},
	".google.protobuf.Int32Value":  {},
	".google.protobuf.Int64Value":  {},
	".google.protobuf.UInt32Value": {},
	".google.protobuf.UInt64Value": {},
	".google.protobuf.FloatValue":  {},
	".google.protobuf.DoubleValue": {},
	".google.protobuf.BoolValue":   {},
	".google.protobuf.BytesValue":  {},

	// Dynamic & structural payloads
	".google.protobuf.Struct":    {},
	".google.protobuf.Value":     {},
	".google.protobuf.FieldMask": {},
	".google.protobuf.Any":       {},
	".google.protobuf.NullValue": {},
}

// LoadSchemaTree reads a compiled protobuf FileDescriptorSet (.pb) from disk
// and translates the requested root message into a pure projection.SchemaTree.
func LoadSchemaTree(descriptorPath, rootMessage string) (projection.SchemaTree, error) {
	if descriptorPath == "" {
		return projection.SchemaTree{}, fmt.Errorf("descriptorPath must not be empty")
	}
	if rootMessage == "" {
		return projection.SchemaTree{}, fmt.Errorf("rootMessage must not be empty")
	}
	raw, err := os.ReadFile(descriptorPath)
	if err != nil {
		return projection.SchemaTree{}, fmt.Errorf("read descriptor set %q: %w", descriptorPath, err)
	}
	return ParseSchemaTree(raw, rootMessage)
}

// ParseSchemaTree parses raw serialized FileDescriptorSet bytes into a pure projection.SchemaTree.
func ParseSchemaTree(raw []byte, rootMessage string) (projection.SchemaTree, error) {
	if rootMessage == "" {
		return projection.SchemaTree{}, fmt.Errorf("rootMessage must not be empty")
	}
	index, err := unmarshalAndIndexDescriptors(raw)
	if err != nil {
		return projection.SchemaTree{}, err
	}
	rootFull, err := index.resolveRoot(rootMessage)
	if err != nil {
		return projection.SchemaTree{}, err
	}
	builder := newSchemaTreeBuilder(index)
	return builder.build(rootFull)
}

type descriptorIndex struct {
	messages map[string]*descriptorpb.DescriptorProto
}

func unmarshalAndIndexDescriptors(raw []byte) (*descriptorIndex, error) {
	var fds descriptorpb.FileDescriptorSet
	if err := proto.Unmarshal(raw, &fds); err != nil {
		return nil, fmt.Errorf("unmarshal FileDescriptorSet: %w", err)
	}
	msgs := make(map[string]*descriptorpb.DescriptorProto)
	for _, f := range fds.GetFile() {
		pkg := f.GetPackage()
		for _, m := range f.GetMessageType() {
			indexMessageType(msgs, pkg, m, "")
		}
	}
	return &descriptorIndex{messages: msgs}, nil
}

func indexMessageType(
	msgs map[string]*descriptorpb.DescriptorProto,
	pkg string,
	m *descriptorpb.DescriptorProto,
	parentPrefix string,
) {
	var full string
	if parentPrefix != "" {
		full = parentPrefix + m.GetName()
	} else if pkg != "" {
		full = "." + pkg + "." + m.GetName()
	} else {
		full = "." + m.GetName()
	}
	msgs[full] = m

	childPrefix := full + "."
	for _, nested := range m.GetNestedType() {
		indexMessageType(msgs, pkg, nested, childPrefix)
	}
}

func (idx *descriptorIndex) resolveRoot(rootMessage string) (string, error) {
	if _, ok := idx.messages[rootMessage]; ok {
		return rootMessage, nil
	}
	if _, ok := idx.messages["."+rootMessage]; ok {
		return "." + rootMessage, nil
	}
	suffix := "." + strings.TrimPrefix(rootMessage, ".")
	var matches []string
	for k := range idx.messages {
		if strings.HasSuffix(k, suffix) {
			matches = append(matches, k)
		}
	}
	if len(matches) == 1 {
		return matches[0], nil
	}
	if len(matches) > 1 {
		sort.Strings(matches)
		return "", fmt.Errorf("ambiguous root_message %q: matched %d candidate messages: %v", rootMessage, len(matches), matches)
	}
	return "", fmt.Errorf("root_message %q not found in FileDescriptorSet", rootMessage)
}

type schemaTreeBuilder struct {
	index *descriptorIndex
}

func newSchemaTreeBuilder(index *descriptorIndex) *schemaTreeBuilder {
	return &schemaTreeBuilder{index: index}
}

func (b *schemaTreeBuilder) build(rootFull string) (projection.SchemaTree, error) {
	msg, ok := b.index.messages[rootFull]
	if !ok || msg == nil {
		return projection.SchemaTree{}, fmt.Errorf("root message %q not found in descriptor index", rootFull)
	}
	parts := strings.Split(rootFull, ".")
	shortName := parts[len(parts)-1]
	seen := map[string]struct{}{rootFull: {}}
	fields := b.buildFields(rootFull, seen)
	return projection.SchemaTree{RootShortName: shortName, Fields: fields}, nil
}

func (b *schemaTreeBuilder) buildFields(msgFull string, seen map[string]struct{}) []projection.SchemaField {
	msg := b.index.messages[msgFull]
	if msg == nil {
		return nil
	}
	out := make([]projection.SchemaField, 0, len(msg.GetField()))
	for _, f := range msg.GetField() {
		sf := b.buildField(f, seen)
		out = append(out, sf)
	}
	return out
}

func (b *schemaTreeBuilder) buildField(f *descriptorpb.FieldDescriptorProto, seen map[string]struct{}) projection.SchemaField {
	isMsg := f.GetType() == descriptorpb.FieldDescriptorProto_TYPE_MESSAGE
	typeName := f.GetTypeName()
	sub := b.index.messages[typeName]
	isMap := isMsg && sub != nil && sub.GetOptions().GetMapEntry()
	_, isWKT := wellKnownLeafMessages[typeName]
	_, isRec := seen[typeName]
	isRep := f.GetLabel() == descriptorpb.FieldDescriptorProto_LABEL_REPEATED && !isMap

	sf := projection.SchemaField{
		Name:        f.GetName(),
		JSONName:    f.GetJsonName(),
		IsMessage:   isMsg,
		IsMap:       isMap,
		IsWellKnown: isMsg && isWKT,
		IsRepeated:  isRep,
		IsRecursive: isMsg && isRec,
	}
	if isMsg && !isMap && !isWKT && !isRec && sub != nil {
		nextSeen := cloneSeen(seen, typeName)
		sf.Children = b.buildFields(typeName, nextSeen)
	}
	return sf
}

func cloneSeen(seen map[string]struct{}, next string) map[string]struct{} {
	out := make(map[string]struct{}, len(seen)+1)
	for k := range seen {
		out[k] = struct{}{}
	}
	out[next] = struct{}{}
	return out
}
