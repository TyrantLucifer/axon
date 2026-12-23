package feishubridge

import (
	"testing"
	"time"
)

func TestOutboundEchoGuardHandlesCrossIDFormatsAndSingleConsumption(t *testing.T) {
	g := newOutboundEchoGuard()
	now := time.Now().UTC()

	// Outbound message sent with one message ID while re-ingested with another ID format.
	g.Record("oc_group_1", "om_sent_001", "/axon  总结一下今天进展\n", now)

	// Inbound echo arrives with om_... ID and whitespace normalization differences -> suppressed!
	if !g.ConsumeIfEcho("oc_group_1", "om_99887766", "/axon 总结一下今天进展", now.Add(5*time.Second)) {
		t.Fatal("expected cross-ID content echo to be suppressed")
	}

	// Second identical message manually sent by the owner afterwards must NOT be permanently swallowed!
	if g.ConsumeIfEcho("oc_group_1", "om_99887799", "/axon 总结一下今天进展", now.Add(10*time.Second)) {
		t.Fatal("expected single-consumption so manual repeat is not swallowed")
	}

	// Exact message ID match also works.
	g.Record("oc_group_2", "om_exact_1", "hello", now)
	if !g.ConsumeIfEcho("oc_group_2", "om_exact_1", "hello", now.Add(2*time.Second)) {
		t.Fatal("expected exact message ID echo to be suppressed")
	}

	// Expired entries are ignored.
	g.Record("oc_group_3", "om_old", "/axon hi", now)
	if g.ConsumeIfEcho("oc_group_3", "om_other", "/axon hi", now.Add(outboundEchoTTL+time.Second)) {
		t.Fatal("expected expired echo entry not to match")
	}
}
