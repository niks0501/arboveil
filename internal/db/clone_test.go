package db

import "testing"

// A table can share the source schema's name, including in another schema.
func TestRebindQualifiedChain(t *testing.T) {
	ddl := "SELECT `shop`.`shop`.`id`, `other`.`shop`.`id`, other.shop.id, shop . shop . id, 'shop.shop.id' FROM `shop`.`shop`"
	want := "SELECT `preview`.`shop`.`id`, `other`.`shop`.`id`, other.shop.id, `preview` . shop . id, 'shop.shop.id' FROM `preview`.`shop`"
	if got := rebind(ddl, "shop", "preview"); got != want {
		t.Fatalf("got %s; want %s", got, want)
	}
}
