package config

import "github.com/confluentinc/confluent-kafka-go/v2/kafka"

type KPConfig struct {
	KafkaConfig          Kafka
	SchemaRegistryConfig SchemaRegistry
}

type Kafka struct {
	ConsumerGroupName           string
	BootstrapServers            string
	SaslMechanism               *string
	SecurityProtocol            *string
	Username                    *string
	Password                    *string
	ConsumerSessionTimeoutMs    *int
	ConsumerAutoOffsetReset     *string
	ClientID                    *string
	MaxMessageBytes             *int
	SocketKeepaliveEnabled      *bool
	ConnectionsMaxIdleTimeoutMs *int
	MaxPollIntervalMs           *int
	MessageTimeoutMs            *int
	Debug                       *string
	PartitionAssignmentStrategy *string // nil = "range,roundrobin" (librdkafka default). Ignored when GroupProtocol == "consumer".
	GroupProtocol               *string // nil defaults (via WithDefaults) to "consumer" — the KIP-848 protocol (requires Kafka 4.0+ brokers). Set "classic" to opt out for older brokers.
	EventsChannelSize           *int    // buffer of the channel that Events() of a producer returns. nil = 1000000, the default of confluent-kafka-go.
}

func (s Kafka) WithDefaults() Kafka {
	return Kafka{
		ConsumerGroupName:           s.ConsumerGroupName,
		BootstrapServers:            s.BootstrapServers,
		SaslMechanism:               s.SaslMechanism,
		SecurityProtocol:            s.SecurityProtocol,
		Username:                    s.Username,
		Password:                    s.Password,
		ConsumerSessionTimeoutMs:    defaultIfNil(s.ConsumerSessionTimeoutMs, 30000),
		ConsumerAutoOffsetReset:     defaultIfNil(s.ConsumerAutoOffsetReset, "earliest"),
		ClientID:                    defaultIfNil(s.ClientID, "rdkafka"),
		SocketKeepaliveEnabled:      defaultIfNil(s.SocketKeepaliveEnabled, false),      // Default for librdkafka
		ConnectionsMaxIdleTimeoutMs: defaultIfNil(s.ConnectionsMaxIdleTimeoutMs, 30000), // Default for librdkafka
		MaxPollIntervalMs:           defaultIfNil(s.MaxPollIntervalMs, 30000),           // Default for librdkafka
		MessageTimeoutMs:            s.MessageTimeoutMs,
		Debug:                       s.Debug,
		PartitionAssignmentStrategy: s.PartitionAssignmentStrategy,
		EventsChannelSize:           s.EventsChannelSize,
		// Default to the KIP-848 consumer protocol. Requires Kafka 4.0+ brokers;
		// set GroupProtocol to "classic" explicitly for older brokers.
		GroupProtocol: defaultIfNil(s.GroupProtocol, "consumer"),
	}
}

type SchemaRegistry struct {
	Endpoint string
	Username string
	Password string
}

func defaultIfNil[T any](value *T, defaultValue T) *T {
	if value == nil {
		return &defaultValue
	}

	return value
}

func GetKafkaConfig(kafkaConfig Kafka) *kafka.ConfigMap {
	cfg := &kafka.ConfigMap{}

	hydrateIfNotNil(cfg, "bootstrap.servers", &kafkaConfig.BootstrapServers)
	hydrateIfNotNil(cfg, "sasl.mechanisms", kafkaConfig.SaslMechanism)
	hydrateIfNotNil(cfg, "security.protocol", kafkaConfig.SecurityProtocol)
	hydrateIfNotNil(cfg, "sasl.username", kafkaConfig.Username)
	hydrateIfNotNil(cfg, "sasl.password", kafkaConfig.Password)
	hydrateIfNotNil(cfg, "debug", kafkaConfig.Debug)
	hydrateIfNotNil(cfg, "client.id", kafkaConfig.ClientID)
	hydrateIfNotNil(cfg, "message.max.bytes", kafkaConfig.MaxMessageBytes)
	hydrateIfNotNil(cfg, "socket.keepalive.enable", kafkaConfig.SocketKeepaliveEnabled)
	hydrateIfNotNil(cfg, "connections.max.idle.ms", kafkaConfig.ConnectionsMaxIdleTimeoutMs)
	hydrateIfNotNil(cfg, "max.poll.interval.ms", kafkaConfig.MaxPollIntervalMs)
	hydrateIfNotNil(cfg, "message.timeout.ms", kafkaConfig.MessageTimeoutMs)

	return cfg
}

func GetKafkaConsumerConfig(config Kafka) *kafka.ConfigMap {
	cfg := GetKafkaConfig(config)
	hydrateIfNotNil(cfg, "group.id", &config.ConsumerGroupName)
	hydrateIfNotNil(cfg, "auto.offset.reset", config.ConsumerAutoOffsetReset)
	hydrateIfNotNil(cfg, "group.protocol", config.GroupProtocol)

	// session.timeout.ms and partition.assignment.strategy are client-side only under the
	// classic protocol. Under the KIP-848 "consumer" protocol they are server-managed, and
	// setting them client-side makes librdkafka raise a fatal config error.
	if config.GroupProtocol == nil || *config.GroupProtocol != "consumer" {
		hydrateIfNotNil(cfg, "session.timeout.ms", config.ConsumerSessionTimeoutMs)
		hydrateIfNotNil(cfg, "partition.assignment.strategy", config.PartitionAssignmentStrategy)
	}
	hydrateIfNotNil(cfg, "debug", config.Debug)

	return cfg
}

func hydrateIfNotNil[T any](cfg *kafka.ConfigMap, key string, value *T) {
	if value == nil {
		return
	}
	// looked at the source code, as of now, there's no error being returned, it's always nil
	_ = cfg.SetKey(key, *value)
}
