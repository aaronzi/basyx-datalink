// SPDX-FileCopyrightText: 2026 the Eclipse BaSyx Authors
//
// SPDX-License-Identifier: MIT

package events

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"log/slog"
	"time"

	"github.com/twmb/franz-go/pkg/kerr"
	"github.com/twmb/franz-go/pkg/kgo"
	"github.com/twmb/franz-go/pkg/kmsg"
	"github.com/twmb/franz-go/pkg/sasl"
	"github.com/twmb/franz-go/pkg/sasl/plain"
	"github.com/twmb/franz-go/pkg/sasl/scram"
)

// Kafka reads the topic to which BaSyx Go publishes its events
// (BASYX_EVENTING_SINKS=kafka). It reads all partitions without a consumer
// group, so every DataLink instance gets every event and nothing is
// committed.
type Kafka struct {
	Brokers []string // host:port
	Topic   string
	TLS     bool
	RootCAs *x509.CertPool // to check the brokers' certificates; the system's if nil
	// ClientCertificate gives DataLink's client certificate to a broker that
	// asks for one (mTLS); none if nil.
	ClientCertificate func(*tls.CertificateRequestInfo) (*tls.Certificate, error)
	// SASL is PLAIN, SCRAM-SHA-256 or SCRAM-SHA-512, or empty for none.
	SASL string
	// Credential gives the user name and password for SASL, read at each
	// connection so that a rotated secret is used on the next one.
	Credential func() (user, password string, err error)
	Log        *slog.Logger
}

// Run delivers the events from one minute before start on, until ctx is
// done. An event can be delivered twice. lost is called when records were
// deleted before they were read, such as by retention, so that events may
// be missing. deliver may block.
func (k *Kafka) Run(ctx context.Context, start time.Time, deliver func(Event), lost func()) {
	opts := []kgo.Opt{
		kgo.SeedBrokers(k.Brokers...),
		kgo.ClientID("datalink"),
		kgo.WithLogger(kafkaLog{k.Log}),
		kgo.ConsumeTopics(k.Topic),
		kgo.ConsumeStartOffset(kgo.NewOffset().AfterMilli(start.Add(-overlap).UnixMilli())),
		// After the broker lost data, lost runs a full discovery anyway.
		kgo.ConsumeResetOffset(kgo.NewOffset().AtEnd()),
	}
	if k.TLS {
		opts = append(opts, kgo.DialTLSConfig(&tls.Config{MinVersion: tls.VersionTLS12, RootCAs: k.RootCAs,
			GetClientCertificate: k.ClientCertificate}))
	}
	if k.SASL != "" {
		opts = append(opts, kgo.SASL(k.mechanism()))
	}
	client, err := kgo.NewClient(opts...)
	if err != nil {
		k.Log.Error("starting the Kafka client of the events failed", "error", err)
		return
	}
	defer client.Close()
	// franz-go waits for a missing topic without an error, so check it here.
	for err := k.topic(ctx, client); err != nil; err = k.topic(ctx, client) {
		k.Log.Warn("reading the topic of the events from Kafka failed", "brokers", k.Brokers, "topic", k.Topic, "error", err, "retry", "10s")
		select {
		case <-ctx.Done():
			return
		case <-time.After(10 * time.Second):
		}
	}
	k.Log.Info("following the events", "brokers", k.Brokers, "topic", k.Topic)
	next := offsets{}
	for {
		fetches := client.PollFetches(ctx)
		if ctx.Err() != nil || fetches.IsClientClosed() {
			return
		}
		fetches.EachError(func(topic string, partition int32, err error) {
			if loss := (*kgo.ErrDataLoss)(nil); errors.As(err, &loss) {
				lost()
			}
			k.Log.Warn("reading the events from Kafka failed", "topic", topic, "partition", partition, "error", err)
		})
		fetches.EachRecord(func(r *kgo.Record) {
			if from, skipped := next.skipped(r.Partition, r.Offset); skipped {
				// franz-go moves past records deleted by retention without an error.
				k.Log.Warn("Kafka deleted records of the events before they were read", "partition", r.Partition, "from", from, "to", r.Offset)
				lost()
			}
			e, ok, err := parse(r.Value)
			if err != nil {
				k.Log.Warn("a Kafka record is no event", "topic", r.Topic, "partition", r.Partition, "offset", r.Offset, "error", err)
			} else if ok {
				deliver(e)
			}
		})
	}
}

// topic asks a broker for the topic, which needs a connection, TLS and SASL.
func (k *Kafka) topic(ctx context.Context, client *kgo.Client) error {
	req := kmsg.NewPtrMetadataRequest()
	t := kmsg.NewMetadataRequestTopic()
	t.Topic = kmsg.StringPtr(k.Topic)
	req.Topics = append(req.Topics, t)
	resp, err := req.RequestWith(ctx, client)
	if err != nil {
		return err
	}
	if len(resp.Topics) != 1 {
		return errors.New("the broker did not describe the topic")
	}
	return kerr.ErrorForCode(resp.Topics[0].ErrorCode)
}

// offsets holds the next offset expected in each partition.
// shortcut: offsets also skip at transaction markers and in compacted
// topics, which BaSyx Go does not use; each would run a full discovery.
type offsets map[int32]int64

// skipped records offset and tells whether records before it were skipped,
// and from which offset on.
func (o offsets) skipped(partition int32, offset int64) (from int64, ok bool) {
	from, seen := o[partition]
	o[partition] = offset + 1
	return from, seen && offset > from
}

// kafkaLog passes franz-go's warnings and errors, such as a refused
// connection or SASL login, to the log.
type kafkaLog struct{ log *slog.Logger }

func (kafkaLog) Level() kgo.LogLevel { return kgo.LogLevelWarn }

func (l kafkaLog) Log(level kgo.LogLevel, msg string, keyvals ...any) {
	if level == kgo.LogLevelError {
		l.log.Error("Kafka: "+msg, keyvals...)
	} else {
		l.log.Warn("Kafka: "+msg, keyvals...)
	}
}

func (k *Kafka) mechanism() sasl.Mechanism {
	auth := func(context.Context) (string, string, error) {
		if k.Credential == nil {
			return "", "", nil
		}
		return k.Credential()
	}
	switch k.SASL {
	case "SCRAM-SHA-256", "SCRAM-SHA-512":
		fn := func(ctx context.Context) (scram.Auth, error) {
			user, password, err := auth(ctx)
			return scram.Auth{User: user, Pass: password}, err
		}
		if k.SASL == "SCRAM-SHA-256" {
			return scram.Sha256(fn)
		}
		return scram.Sha512(fn)
	default:
		return plain.Plain(func(ctx context.Context) (plain.Auth, error) {
			user, password, err := auth(ctx)
			return plain.Auth{User: user, Pass: password}, err
		})
	}
}
