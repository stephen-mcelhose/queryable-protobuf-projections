package protoadapter

import (
	"fmt"
	"os"
	"strings"

	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/descriptorpb"

	"github.com/stephen-mcelhose/queryable-protobuf-projections/pkg/projection"
)

var wellKnownLeafMessages = map[string]struct{}{
	".google.protobuf.Timestamp":   {},
	".google.type.Date":            {},
	".google.protobuf.Struct":      {},
	".google.protobuf.Value":       {},
	".google.protobuf.FieldMask":   {},
	".google.protobuf.StringValue": {},
}

// LoadSchemaTree reads a compiled protobuf FileDescriptorSet (.pb) and translates
// the requested root message into a pure projection.SchemaTree.
func LoadSchemaTree(descriptorPath string, rootMessage string) (projection.SchemaTree, error) {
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
	var fds descriptorpb.FileDescriptorSet
	if err := proto.Unmarshal(raw, &fds); err != nil {
		return projection.SchemaTree{}, fmt.Errorf("unmarshal FileDescriptorSet: %w", err)
	}
	msgs := indexMessages(&fds)
	rootFull, err := resolveRoot(msgs, rootMessage)
	if err != nil {
		return projection.SchemaTree{}, err
	}
	parts := strings.Split(rootFull, ".")
	shortName := parts[len(parts)-1]
	fields := buildFields(msgs, rootFull, map[string]struct{}{rootFull: {}})
	return projection.SchemaTree{RootShortName: shortName, Fields: fields}, nil
}

func indexMessages(fds *descriptorpb.FileDescriptorSet) map[string]*descriptorpb.DescriptorProto {
	msgs := map[string]*descriptorpb.DescriptorProto{}
	var reg func(pkg string, m *descriptorpb.DescriptorProto, prefix string)
	reg = func(pkg string, m *descriptorpb.DescriptorProto, prefix string) {
		full := "." + prefix + m.GetName()
		if pkg != "" {
			full = "." + pkg + "." + prefix + m.GetName()
		}
		msgs[full] = m
		for _, nested := range m.GetNestedType() {
			reg(pkg, nested, prefix+m.GetName()+".")
		}
	}
	for _, f := range fds.GetFile() {
		for _, m := range f.GetMessageType() {
			reg(f.GetPackage(), m, "")
		}
	}
	return msgs
}

func resolveRoot(msgs map[string]*descriptorpb.DescriptorProto, rootMessage string) (string, error) {
	if _, ok := msgs[rootMessage]; ok {
		return rootMessage, nil
	}
	if _, ok := msgs["."+rootMessage]; ok {
		return "." + rootMessage, nil
	}
	suffix := "." + strings.TrimPrefix(rootMessage, ".")
	var matches []string
	for k := range msgs {
		if strings.HasSuffix(k, suffix) {
			matches = append(matches, k)
		}
	}
	if len(matches) == 1 {
		return matches[0], nil
	}
	if len(matches) > 1 {
		var v2 []string
		for _, m := range matches {
			if strings.Contains(m, ".v2.") {
				v2 = append(v2, m)
			}
		}
		if len(v2) == 1 {
			return v2[0], nil
		}
		return "", fmt.Errorf("ambiguous root_message %q: matched %d messages", rootMessage, len(matches))
	}
	return "", fmt.Errorf("root_message %q not found in FileDescriptorSet", rootMessage)
}

func buildFields(
	msgs map[string]*descriptorpb.DescriptorProto,
	msgFull string,
	seen map[string]struct{},
) []projection.SchemaField {
	msg := msgs[msgFull]
	out := make([]projection.SchemaField, 0, len(msg.GetField()))
	for _, f := range msg.GetField() {
		isMsg := f.GetType() == descriptorpb.FieldDescriptorProto_TYPE_MESSAGE
		sub := msgs[f.GetTypeName()]
		isMap := isMsg && sub != nil && sub.GetOptions().GetMapEntry()
		_, isWKT := wellKnownLeafMessages[f.GetTypeName()]
		_, isRec := seen[f.GetTypeName()]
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
			nextSeen := make(map[string]struct{}, len(seen)+1)
			for k := range seen {
				nextSeen[k] = struct{}{}
			}
			nextSeen[f.GetTypeName()] = struct{}{}
			sf.Children = buildFields(msgs, f.GetTypeName(), nextSeen)
		}
		out = append(out, sf)
	}
	return out
}
