package platform

import (
	"context"
	"crypto/tls"
	"fmt"
	"gitea.com/tnthub/tnt/internal/testdb"
	"net"
	"testing"

	"gitea.com/tnthub/tnt/internal/api"
	"gitea.com/tnthub/tnt/internal/node"
	"gitea.com/tnthub/tnt/internal/pki"
	"gitea.com/tnthub/tnt/internal/sandbox"
	"gitea.com/tnthub/tnt/internal/store"
)

// Gherkin scenario: 机器替别的 project 的箱子发布端口 (features/gateway.feature)
//
// The machine is the platform's own: it carries the boxes of other
// projects and publishes their ports on their behalf. The publish belongs
// to the project that asked for the way in, and the machine is not that
// project — so the gateway may not ask the machine whether it owns the
// publish. What it asks is whether the machine carries the box.
func TestGateway_AMachinePublishesAnotherProjectsBox(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)

	statePath := testdb.DSN(t)
	db := store.NewStore(statePath)

	// The machine: the platform's own project. It is the first one, and
	// the first project on an empty platform is the system project.
	machine := newTestProject(t, db, "tok_machine")

	// The client: another project, with a box of its own on the machine.
	client := newTestProject(t, db, "tok_client")

	machineBackend := store.NewBackend(db, machine.id)
	fleet, err := machineBackend.CreateFleet(ctx, "team", api.FleetSettings{})
	if err != nil {
		t.Fatalf("CreateFleet failed: %v", err)
	}
	if _, err := machineBackend.RegisterNode(ctx, fleet.ID, "web-01", false); err != nil {
		t.Fatalf("RegisterNode failed: %v", err)
	}

	// The client may use the machine: the system project puts it on the
	// member list.
	if _, err := machineBackend.AddMember(ctx, fleet.ID, client.id); err != nil {
		t.Fatalf("AddMember failed: %v", err)
	}
	clientBackend := store.NewBackend(db, client.id)

	box, err := clientBackend.CreateBox(ctx, "web")
	if err != nil {
		t.Fatalf("CreateBox failed: %v", err)
	}
	publish, err := clientBackend.CreatePublish(ctx, box.ID, 22)
	if err != nil {
		t.Fatalf("CreatePublish failed: %v", err)
	}
	if publish.Project != client.id {
		t.Fatalf("the publish belongs to %s, want the client's project %s", publish.Project, client.id)
	}

	gw, err := NewGatewayAt(statePath)
	if err != nil {
		t.Fatalf("NewGatewayAt failed: %v", err)
	}
	ln, err := gw.Listen(LoopbackAddr)
	if err != nil {
		t.Fatalf("Listen failed: %v", err)
	}
	go gw.Serve(ctx, ln)
	t.Cleanup(func() { ln.Close() })

	// The machine's side: it publishes the port of a box that is not
	// its own.
	stand := sandbox.NewStub()
	t.Cleanup(func() { stand.Close() })
	if _, err := stand.Ensure(ctx, "web", 22); err != nil {
		t.Fatalf("the stand-in sandbox failed: %v", err)
	}

	srv := NewLocalServer(statePath)
	issued, err := srv.IssueClient(machine.id)
	if err != nil {
		t.Fatalf("IssueClient failed: %v", err)
	}
	tlsConfig, err := pki.ClientConfig(issued.Certificate, issued.PrivateKey, authorityOf(t, statePath).PEM())
	if err != nil {
		t.Fatalf("ClientConfig failed: %v", err)
	}

	publisher := node.NewPublisher(func(context.Context) (*tls.Config, error) {
		return tlsConfig, nil
	})
	publisher.SetGateway(ln.Addr().String())
	carried, ok := db.BoxByID(publish.Box)
	if !ok {
		t.Fatalf("the box %s is not in the database", publish.Box)
	}
	publisher.SetNodeID(carried.Node)
	// The connection into the box is made by the box: a box that was
	// restarted has another address and the machine is asked again.
	dialer := func(ctx context.Context, refresh bool) (net.Conn, error) {
		return stand.Dial(ctx, "web", "127.0.0.1", publish.Port)
	}

	// The publish is accepted: the machine carries the box, and that is
	// what says the machine may.
	if err := publisher.Publish(ctx, publish.ID, publish.Box, publish.Port, dialer); err != nil {
		t.Fatalf("the gateway refused the machine's publish: %v", err)
	}
	t.Cleanup(publisher.Close)
}

// Gherkin scenario: 机器替别的 project 的箱子发布端口 (features/gateway.feature)
//
// Only the platform's own machines publish. A client that asks for a way
// in does not get to open one itself.
func TestGateway_AStrangerDoesNotPublish(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)

	statePath := testdb.DSN(t)
	db := store.NewStore(statePath)

	machine := newTestProject(t, db, "tok_machine")
	client := newTestProject(t, db, "tok_client")

	machineBackend := store.NewBackend(db, machine.id)
	fleet, err := machineBackend.CreateFleet(ctx, "team", api.FleetSettings{})
	if err != nil {
		t.Fatalf("CreateFleet failed: %v", err)
	}
	if _, err := machineBackend.RegisterNode(ctx, fleet.ID, "web-01", false); err != nil {
		t.Fatalf("RegisterNode failed: %v", err)
	}
	if _, err := machineBackend.AddMember(ctx, fleet.ID, client.id); err != nil {
		t.Fatalf("AddMember failed: %v", err)
	}
	clientBackend := store.NewBackend(db, client.id)
	box, err := clientBackend.CreateBox(ctx, "web")
	if err != nil {
		t.Fatalf("CreateBox failed: %v", err)
	}
	publish, err := clientBackend.CreatePublish(ctx, box.ID, 22)
	if err != nil {
		t.Fatalf("CreatePublish failed: %v", err)
	}

	gw, err := NewGatewayAt(statePath)
	if err != nil {
		t.Fatalf("NewGatewayAt failed: %v", err)
	}
	ln, err := gw.Listen(LoopbackAddr)
	if err != nil {
		t.Fatalf("Listen failed: %v", err)
	}
	go gw.Serve(ctx, ln)
	t.Cleanup(func() { ln.Close() })

	// The stranger: a project that is not the platform's own, with a
	// certificate the platform signed.
	srv := NewLocalServer(statePath)
	issued, err := srv.IssueClient(client.id)
	if err != nil {
		t.Fatalf("IssueClient failed: %v", err)
	}
	tlsConfig, err := pki.ClientConfig(issued.Certificate, issued.PrivateKey, authorityOf(t, statePath).PEM())
	if err != nil {
		t.Fatalf("ClientConfig failed: %v", err)
	}

	publisher := node.NewPublisher(func(context.Context) (*tls.Config, error) {
		return tlsConfig, nil
	})
	publisher.SetGateway(ln.Addr().String())
	carried, ok := db.BoxByID(publish.Box)
	if !ok {
		t.Fatalf("the box %s is not in the database", publish.Box)
	}
	publisher.SetNodeID(carried.Node)
	dialer := func(ctx context.Context, refresh bool) (net.Conn, error) {
		return nil, fmt.Errorf("the stranger has no box")
	}

	// The publish is refused: the stranger is not a machine of the
	// platform.
	err = publisher.Publish(ctx, publish.ID, publish.Box, publish.Port, dialer)
	if err == nil {
		t.Fatal("the gateway accepted a publish from a stranger")
	}
	t.Cleanup(publisher.Close)
}
