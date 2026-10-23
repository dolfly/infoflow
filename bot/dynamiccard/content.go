package dynamiccard

import "encoding/json"

// SchemeV1 is the only supported dynamic-card content scheme.
const SchemeV1 = "1"

// DynamicCardContent is the scheme=1 card content: a config and an ordered list
// of components.
type DynamicCardContent struct {
	Scheme string   `json:"scheme"`
	Body   CardBody `json:"body"`
}

// CardBody holds the optional card config and the top-level components.
type CardBody struct {
	Config   *CardConfig   `json:"config,omitempty"`
	Children ComponentList `json:"children"`
}

// CardConfig holds the card-level layout config. The desktop max width applies
// only when positive; mobile clients ignore it.
type CardConfig struct {
	MaxWidthDesktop *int `json:"max_width_desktop,omitempty"`
	Spacing         *int `json:"spacing,omitempty"`
}

// NewContent builds a scheme=1 content value from the given components.
func NewContent(children ...Component) *DynamicCardContent {
	if children == nil {
		children = ComponentList{}
	}
	return &DynamicCardContent{
		Scheme: SchemeV1,
		Body:   CardBody{Children: ComponentList(children)},
	}
}

// MarshalJSON injects the protocol-fixed scheme "1" when the caller left it
// empty; any other explicit value is preserved so validation can report it.
func (c DynamicCardContent) MarshalJSON() ([]byte, error) {
	type alias DynamicCardContent
	value := alias(c)
	if value.Scheme == "" {
		value.Scheme = SchemeV1
	}
	return json.Marshal(value)
}
