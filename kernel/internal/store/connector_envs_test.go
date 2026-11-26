package store

import "testing"

// Contract 0079 §2: one active environment per (org, connector); setting it again replaces it, and a switch drops the
// company connector's test state (rk_connector_checks) in the same call.
func TestConnectorEnvironmentChoice(t *testing.T) {
	ctx, db := connectorCheckDB(t)
	if c, err := GetConnectorEnvironment(ctx, db, "o1", "pay"); err != nil || c != nil {
		t.Fatalf("no row: %v, %v", c, err)
	}
	if err := SaveConnectorTest(ctx, db, "o1", "pay", "h1", "owner@x.id", true, nil); err != nil {
		t.Fatal(err)
	}
	from, err := SetConnectorEnvironment(ctx, db, "o1", "pay", "production", "owner@x.id")
	if err != nil || from != "" {
		t.Fatalf("first set: from %q, %v", from, err)
	}
	if c, _ := GetConnectorCheck(ctx, db, "o1", "pay"); c != nil {
		t.Errorf("test state kept after a switch: %+v", c)
	}
	from, err = SetConnectorEnvironment(ctx, db, "o1", "pay", "sandbox", "admin@x.id")
	if err != nil || from != "production" {
		t.Fatalf("second set: from %q, %v", from, err)
	}
	c, err := GetConnectorEnvironment(ctx, db, "o1", "pay")
	if err != nil || c == nil || c.Environment != "sandbox" || c.SetBy != "admin@x.id" || c.SetAt.IsZero() {
		t.Fatalf("got %+v, %v", c, err)
	}
	if _, err := SetConnectorEnvironment(ctx, db, "o2", "pay", "production", "x"); err != nil {
		t.Fatal(err)
	}
	all, err := ConnectorEnvironmentsOf(ctx, db, "o1")
	if err != nil || len(all) != 1 || all["pay"] != "sandbox" {
		t.Fatalf("all of o1: %v, %v", all, err)
	}
}
