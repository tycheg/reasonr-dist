package e2e

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/twmb/franz-go/pkg/kgo"
	"github.com/twmb/franz-go/pkg/kmsg"

	"github.com/tycheg/reasonr-engine/kind/kindtest"
	reasonrd "github.com/tycheg/reasonr-engine/server"
	_ "github.com/tycheg/reasonr-kafka/src"
)

// listTopics returns the topics that reasonrd topics --format json names
// with the arguments args, by component: name → component.
func listTopics(t *testing.T, args ...string) map[string]string {
	t.Helper()
	var out, log kindtest.Buffer
	if code := reasonrd.Run(context.Background(), append([]string{"topics", "--format", "json"}, args...), &out, &log); code != 0 {
		t.Fatalf("reasonrd topics: %d\n%s", code, log.String())
	}
	var list struct {
		Version int
		Topics  []struct{ Name, Component string }
	}
	if err := json.Unmarshal([]byte(out.String()), &list); err != nil || list.Version != 1 {
		t.Fatalf("reasonrd topics: %v\n%s", err, out.String())
	}
	got := map[string]string{}
	for _, tp := range list.Topics {
		got[tp.Name] = tp.Component
	}
	return got
}

// deleteTopicsLater deletes the topics at the end of the test.
func deleteTopicsLater(t *testing.T, addr string, topics []string) {
	t.Cleanup(func() {
		admin, err := kgo.NewClient(kgo.SeedBrokers(addr))
		if err != nil {
			return
		}
		defer admin.Close()
		del := kmsg.NewPtrDeleteTopicsRequest()
		del.TopicNames = topics
		_, _ = del.RequestWith(context.Background(), admin)
	})
}

// partitions returns the number of partitions of existing topics.
func partitions(t *testing.T, addr string, topics []string) map[string]int {
	t.Helper()
	admin, err := kgo.NewClient(kgo.SeedBrokers(addr))
	if err != nil {
		t.Fatal(err)
	}
	defer admin.Close()
	req := kmsg.NewPtrMetadataRequest()
	for _, name := range topics {
		rt := kmsg.NewMetadataRequestTopic()
		rt.Topic = kmsg.StringPtr(name)
		req.Topics = append(req.Topics, rt)
	}
	resp, err := req.RequestWith(context.Background(), admin)
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]int{}
	for _, rt := range resp.Topics {
		if rt.Topic != nil && rt.ErrorCode == 0 {
			out[*rt.Topic] = len(rt.Partitions)
		}
	}
	return out
}

// TestKafkaBus checks the Kafka bus and request transport in the server
// (RFC §31): reasonrd topics names the topics of events, notifications and
// requests; without the topics serve and migrate refuse; migrate creates
// them by create_topics, test mode always does. The events of API commands
// come from the event store, notifications after commit, with CloudEvents
// attributes; personal arguments are null.
func TestKafkaBus(t *testing.T) {
	addr := os.Getenv("REASONR_TEST_KAFKA")
	if addr == "" {
		t.Skip("REASONR_TEST_KAFKA is not set")
	}
	prefix := fmt.Sprintf("reasonrd-%d", time.Now().UnixNano())
	config := func(create string) string {
		cfg := filepath.Join(t.TempDir(), "engine.yaml")
		if err := os.WriteFile(cfg, []byte(fmt.Sprintf(`
stores:
  main: { type: memory }
state: main
events: main
bus: { type: kafka, brokers: [%[1]s], topic: "%[2]s.{kind}.{type}", notifications: true%[3]s }
integrations:
  Payments: { type: kafka, brokers: [%[1]s], topic: "%[2]s.request.{system}"%[3]s }
crypto:
  kms: { type: local, key: "AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA=" }
ingress:
  - { type: http, listen: "127.0.0.1:0" }
`, addr, prefix, create)), 0o644); err != nil {
			t.Fatal(err)
		}
		return cfg
	}
	cfg := config("")
	model := kindtest.ModelDir("taxi")
	listed := listTopics(t, "--config", cfg, "--model", model)
	if listed[prefix+".event.Ordering.Order"] != "bus" || listed[prefix+".notification.Ordering.Order"] != "bus" ||
		listed[prefix+".request.Payments"] != "integrations.Payments" || listed[prefix+".request.Matching"] != "" {
		t.Fatalf("reasonrd topics: %v", listed)
	}
	topics := slices.Sorted(maps.Keys(listed))
	deleteTopicsLater(t, addr, topics)
	for _, cmd := range []string{"serve", "migrate"} {
		var log kindtest.Buffer
		if code := reasonrd.Run(context.Background(), []string{cmd, "--config", cfg, "--model", model}, os.Stdout, &log); code == 0 ||
			!strings.Contains(log.String(), "no topics "+strings.Join(topics, ", ")+" — ") || !strings.Contains(log.String(), "reasonrd migrate") {
			t.Fatalf("%s without topics: %d\n%s", cmd, code, log.String())
		}
	}
	cfg = config(", create_topics: { partitions: 2 }")
	var log kindtest.Buffer
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second) // a server that started will stop
	defer cancel()
	if code := reasonrd.Run(ctx, []string{"serve", "--config", cfg, "--model", model}, os.Stdout, &log); code == 0 || len(partitions(t, addr, topics)) != 0 {
		t.Fatalf("serve with create_topics created topics or started: %d\n%s", code, log.String())
	}
	if code := reasonrd.Run(context.Background(), []string{"migrate", "--config", cfg, "--model", model}, os.Stdout, &log); code != 0 {
		t.Fatalf("migrate: %d\n%s", code, log.String())
	}
	// A new topic reaches the broker metadata with a delay.
	created := partitions(t, addr, topics)
	for deadline := time.Now().Add(10 * time.Second); len(created) != len(topics) && time.Now().Before(deadline); created = partitions(t, addr, topics) {
		time.Sleep(100 * time.Millisecond)
	}
	if got := created; len(got) != len(topics) || got[prefix+".request.Payments"] != 2 || got[prefix+".event.Ordering.Order"] != 2 {
		t.Fatalf("migrate created %v of %v\n%s", got, topics, log.String())
	}

	base, stop := server(t, "--config", cfg, "--model", model, "--test")
	defer stop()
	const (
		c1 = "00000000-0000-4000-8000-0000000000c1"
		o1 = "00000000-0000-4000-8000-0000000000a1"
	)
	cust := "Test actor=Customer:" + c1
	if code, body := call(t, base, "POST", "/api/Customer/"+c1+"/SignUp", cust, `{"phoneNumber":"+79990000000"}`); code != 200 {
		t.Fatalf("SignUp: %d %s", code, body)
	}
	ride := `{"orderId":"` + o1 + `","orderRoute":{"from":{"lat":55.75,"lon":37.62},"to":{"lat":55.75,"lon":37.62},"distanceKm":3},"requestedClass":"economy"}`
	if code, body := call(t, base, "POST", "/api/Customer/"+c1+"/OrderTaxi", cust, ride); code != 200 {
		t.Fatalf("OrderTaxi: %d %s", code, body)
	}
	got := map[string]*kgo.Record{} // ce_type → record
	kafkaRead(t, addr, func(rs []*kgo.Record) bool {
		for _, r := range rs {
			got[header(r, "ce_type")] = r
		}
		return got["Ordering.Customer.signedUp"] != nil && got["Ordering.Order.placed"] != nil && got["Ordering.Order.orderPlaced"] != nil
	}, prefix+".event.Ordering.Customer", prefix+".event.Ordering.Order", prefix+".notification.Ordering.Order")
	if r := got["Ordering.Customer.signedUp"]; string(r.Value) != `{"phoneNumber":null}` || string(r.Key) != c1 ||
		header(r, "ce_source") != "reasonr/default/Ordering.Customer" || header(r, "ce_kind") != "event" || header(r, "ce_subject") != c1 {
		t.Errorf("signedUp: key %s, body %s, headers %v", r.Key, r.Value, r.Headers)
	}
	if r := got["Ordering.Order.placed"]; string(r.Key) != o1 || r.Topic != prefix+".event.Ordering.Order" {
		t.Errorf("placed: topic %s, key %s", r.Topic, r.Key)
	}
	if r := got["Ordering.Order.orderPlaced"]; string(r.Key) != c1 || header(r, "ce_kind") != "notification" ||
		!strings.HasPrefix(header(r, "ce_id"), "default/") || !strings.Contains(header(r, "ce_id"), "/n") {
		t.Errorf("orderPlaced: key %s, headers %v", r.Key, r.Headers)
	}
}

// TestKafkaTestModeTopics: reasonrd --test creates the missing topics
// itself — without create_topics, with one partition.
func TestKafkaTestModeTopics(t *testing.T) {
	addr := os.Getenv("REASONR_TEST_KAFKA")
	if addr == "" {
		t.Skip("REASONR_TEST_KAFKA is not set")
	}
	cfg := filepath.Join(t.TempDir(), "engine.yaml")
	if err := os.WriteFile(cfg, []byte(fmt.Sprintf(`
stores:
  main: { type: memory }
state: main
events: main
bus: { type: kafka, brokers: [%s], topic: "reasonrd-test-%d.{kind}.{type}" }
ingress:
  - { type: http, listen: "127.0.0.1:0" }
`, addr, time.Now().UnixNano())), 0o644); err != nil {
		t.Fatal(err)
	}
	model := kindtest.ModelDir("taxi")
	topics := slices.Sorted(maps.Keys(listTopics(t, "--config", cfg, "--model", model, "--test")))
	deleteTopicsLater(t, addr, topics)
	base, stop := server(t, "--config", cfg, "--model", model, "--test")
	if code, body := call(t, base, "GET", "/openapi.json", "", ""); code != 200 {
		t.Fatalf("server: %d %s", code, body)
	}
	stop()
	got := partitions(t, addr, topics)
	if len(topics) == 0 || len(got) != len(topics) {
		t.Fatalf("created %v of %v", got, topics)
	}
	for name, p := range got {
		if p != 1 {
			t.Errorf("%s: %d partitions", name, p)
		}
	}
}

// kafkaRead reads the records of the topics from the start until done
// returns true (up to 20 s) and returns them in read order.
func kafkaRead(t *testing.T, addr string, done func([]*kgo.Record) bool, topics ...string) []*kgo.Record {
	t.Helper()
	reader, err := kgo.NewClient(kgo.SeedBrokers(addr), kgo.ConsumeTopics(topics...),
		kgo.ConsumeResetOffset(kgo.NewOffset().AtStart()), kgo.FetchMaxWait(200*time.Millisecond))
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	var out []*kgo.Record
	for !done(out) {
		fs := reader.PollFetches(ctx)
		if ctx.Err() != nil {
			t.Fatalf("%d records read:\n%s", len(out), describe(out))
		}
		out = append(out, fs.Records()...)
	}
	return out
}

// header returns a record header.
func header(r *kgo.Record, key string) string {
	for _, h := range r.Headers {
		if h.Key == key {
			return string(h.Value)
		}
	}
	return ""
}

// describe gives the records one per line: topic, ce_id, ce_type, key, body.
func describe(rs []*kgo.Record) string {
	var b strings.Builder
	for _, r := range rs {
		fmt.Fprintf(&b, "%s %s %s %s %s\n", r.Topic, header(r, "ce_id"), header(r, "ce_type"), r.Key, r.Value)
	}
	return b.String()
}
