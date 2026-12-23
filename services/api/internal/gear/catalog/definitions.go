// Package catalog indexes the types of equipment and parts and validates the
// references between them.
package catalog

// MaxSubfieldDepth limits the nesting of attribute subfields. A root
// attribute has depth 0, its immediate subfields have depth 1.
const MaxSubfieldDepth = 5
