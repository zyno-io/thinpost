package edgesession

import (
	"testing"

	controlv1 "github.com/zyno-io/thinpost/api/control/v1"
	"github.com/zyno-io/thinpost/internal/journal"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protodesc"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/types/descriptorpb"
	"google.golang.org/protobuf/types/dynamicpb"
)

// preS34Result is DeliveryResult as an older build declares it: fields 1-5 only.
// An old control plane decodes a new worker's result into this shape, keeps the
// unknown fields 6 and 7, and echoes the same message in the acknowledgement.
func preS34Result(t *testing.T) *dynamicpb.Message { return preResult(t, false) }

// preS54Result adds fields 6 and 7, so only field 8 (smtp_text) is unknown.
func preS54Result(t *testing.T) *dynamicpb.Message { return preResult(t, true) }

func preResult(t *testing.T, withStage bool) *dynamicpb.Message {
	t.Helper()
	field := func(name string, number int32, kind descriptorpb.FieldDescriptorProto_Type) *descriptorpb.FieldDescriptorProto {
		return &descriptorpb.FieldDescriptorProto{Name: proto.String(name), Number: proto.Int32(number), Type: kind.Enum(), Label: descriptorpb.FieldDescriptorProto_LABEL_OPTIONAL.Enum()}
	}
	fields := []*descriptorpb.FieldDescriptorProto{
		field("attempt_id", 1, descriptorpb.FieldDescriptorProto_TYPE_STRING),
		field("delivery_id", 2, descriptorpb.FieldDescriptorProto_TYPE_STRING),
		field("epoch", 3, descriptorpb.FieldDescriptorProto_TYPE_UINT64),
		field("outcome", 4, descriptorpb.FieldDescriptorProto_TYPE_INT32),
		field("smtp_code", 5, descriptorpb.FieldDescriptorProto_TYPE_UINT32),
	}
	if withStage {
		fields = append(fields, field("smtp_stage", 6, descriptorpb.FieldDescriptorProto_TYPE_INT32), field("smtp_enhanced", 7, descriptorpb.FieldDescriptorProto_TYPE_STRING))
	}
	file, err := protodesc.NewFile(&descriptorpb.FileDescriptorProto{
		Name: proto.String("preResult.proto"), Package: proto.String("preResult"), Syntax: proto.String("proto3"),
		MessageType: []*descriptorpb.DescriptorProto{{Name: proto.String("DeliveryResult"), Field: fields}},
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	return dynamicpb.NewMessage(file.Messages().ByName("DeliveryResult"))
}

func newResult() *controlv1.DeliveryResult {
	return &controlv1.DeliveryResult{AttemptId: "attempt", DeliveryId: "delivery", Epoch: 3, Outcome: controlv1.DeliveryOutcome_DELIVERY_OUTCOME_REJECTED, SmtpCode: 550, SmtpStage: controlv1.SmtpStage_SMTP_STAGE_RCPT, SmtpEnhanced: "5.1.1", SmtpText: "5.1.1 <to@example.net> unknown user"}
}

// New Edge with an old control plane: the unknown fields survive the old
// control plane's decode and re-encode, so the exact-match acknowledgement holds.
func TestNewWorkerResultSurvivesOldControlEcho(t *testing.T) {
	sent := newResult()
	wire, err := proto.Marshal(sent)
	if err != nil {
		t.Fatal(err)
	}
	old := preS34Result(t)
	if err = proto.Unmarshal(wire, old); err != nil {
		t.Fatal(err)
	}
	// The old control plane understands its own fields...
	if old.Get(old.Descriptor().Fields().ByName("smtp_code")).Uint() != 550 {
		t.Fatal("old shape lost a known field")
	}
	// ...and echoes the whole message.
	echo, err := proto.Marshal(old)
	if err != nil {
		t.Fatal(err)
	}
	var acked controlv1.DeliveryResult
	if err = proto.Unmarshal(echo, &acked); err != nil {
		t.Fatal(err)
	}
	if !sameResult(sent, &acked) {
		t.Fatalf("acknowledgement of a new result through an old control plane does not match: %v vs %v", sent, &acked)
	}
	// A result with a different stage or code is still rejected.
	for _, change := range []func(*controlv1.DeliveryResult){
		func(r *controlv1.DeliveryResult) { r.SmtpStage = controlv1.SmtpStage_SMTP_STAGE_DATA },
		func(r *controlv1.DeliveryResult) { r.SmtpEnhanced = "5.1.10" },
		func(r *controlv1.DeliveryResult) { r.SmtpEnhanced = "" },
	} {
		other := proto.Clone(&acked).(*controlv1.DeliveryResult)
		change(other)
		if sameResult(sent, other) {
			t.Fatal("changed stage or enhanced code accepted")
		}
	}
}

// The same through a schema-53 control plane, which knows fields 1-7 and keeps
// only smtp_text as an unknown field. Text is never part of the comparison, so
// an acknowledgement with the text cleared or changed still matches.
func TestResultTextSurvivesSchema53ControlEchoAndIsNotCompared(t *testing.T) {
	sent := newResult()
	wire, err := proto.Marshal(sent)
	if err != nil {
		t.Fatal(err)
	}
	old := preS54Result(t)
	if err = proto.Unmarshal(wire, old); err != nil {
		t.Fatal(err)
	}
	if old.Get(old.Descriptor().Fields().ByName("smtp_enhanced")).String() != "5.1.1" {
		t.Fatal("schema-53 shape lost a known field")
	}
	echo, err := proto.Marshal(old)
	if err != nil {
		t.Fatal(err)
	}
	var acked controlv1.DeliveryResult
	if err = proto.Unmarshal(echo, &acked); err != nil || acked.SmtpText != sent.SmtpText || !sameResult(sent, &acked) {
		t.Fatalf("echo through a schema-53 control plane: %v %v", &acked, err)
	}
	for _, text := range []string{"", "another text"} {
		other := proto.Clone(&acked).(*controlv1.DeliveryResult)
		other.SmtpText = text
		if !sameResult(sent, other) {
			t.Fatalf("acknowledgement text %q changed the comparison", text)
		}
	}
}

// Old Edge with a new control plane: no stage or code on the wire, the echo has
// none, and the comparison holds.
func TestOldWorkerResultIsAcknowledgedByNewControl(t *testing.T) {
	old := preS34Result(t)
	fields := old.Descriptor().Fields()
	old.Set(fields.ByName("attempt_id"), protoString("attempt"))
	old.Set(fields.ByName("delivery_id"), protoString("delivery"))
	wire, err := proto.Marshal(old)
	if err != nil {
		t.Fatal(err)
	}
	var received controlv1.DeliveryResult
	if err = proto.Unmarshal(wire, &received); err != nil {
		t.Fatal(err)
	}
	if received.SmtpStage != controlv1.SmtpStage_SMTP_STAGE_UNSPECIFIED || received.SmtpEnhanced != "" {
		t.Fatal("old result decoded with a stage")
	}
	echo, _ := proto.Marshal(&received)
	var acked controlv1.DeliveryResult
	if err = proto.Unmarshal(echo, &acked); err != nil || !sameResult(&received, &acked) {
		t.Fatal("echo mismatch", err)
	}
}

// A result replayed from the journal carries the stage and code it was stored
// with, and the acknowledgement it produces deletes the journal entry.
func TestJournalReplayCarriesStageAndAcknowledges(t *testing.T) {
	attempt := journal.Attempt{ID: "attempt", DeliveryID: "delivery", Epoch: 3, Outcome: journal.Rejected, SMTPCode: 550, SMTPStage: "RCPT", SMTPEnhanced: "5.1.1"}
	result, err := toResult(attempt)
	if err != nil || !sameResult(result, newResult()) {
		t.Fatalf("replayed result %v %v", result, err)
	}
	if result.SmtpText == newResult().SmtpText || result.SmtpText != "" {
		t.Fatalf("a journal replay carries reply text: %q", result.SmtpText)
	}
	legacy, err := toResult(journal.Attempt{ID: "attempt", DeliveryID: "delivery", Epoch: 3, Outcome: journal.Rejected, SMTPCode: 550})
	if err != nil || legacy.SmtpStage != controlv1.SmtpStage_SMTP_STAGE_UNSPECIFIED || legacy.SmtpEnhanced != "" {
		t.Fatalf("legacy journal entry replayed with a stage: %v %v", legacy, err)
	}
}

func protoString(s string) protoreflect.Value { return protoreflect.ValueOfString(s) }
