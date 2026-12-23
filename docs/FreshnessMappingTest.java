// SPDX-FileCopyrightText: 2026 the Eclipse BaSyx Authors
//
// SPDX-License-Identifier: MIT

package dk.aau.smartproductionlab.dmp.management.compiler;

import static org.junit.jupiter.api.Assertions.*;

import com.google.gson.JsonObject;
import com.google.gson.JsonParser;
import com.sun.net.httpserver.HttpServer;
import dk.aau.smartproductionlab.dmp.core.plan.MappingRoute;
import dk.aau.smartproductionlab.dmp.core.plan.Source;
import dk.aau.smartproductionlab.dmp.management.model.WireProjection;
import dk.aau.smartproductionlab.dmp.management.repository.AasReferenceResolver;
import dk.aau.smartproductionlab.dmp.management.repository.AasRepositoryClient;
import dk.aau.smartproductionlab.dmp.management.repository.FakeAasRepository;
import dk.aau.smartproductionlab.dmp.mqtt.configuration.MqttSubscription;
import dk.aau.smartproductionlab.dmp.mqtt.testing.Mqtt5TestBroker;
import java.net.InetSocketAddress;
import java.net.URI;
import java.nio.charset.StandardCharsets;
import java.nio.file.Files;
import java.nio.file.Path;
import java.util.Map;
import java.util.concurrent.ConcurrentHashMap;
import java.util.concurrent.TimeUnit;
import org.apache.camel.builder.RouteBuilder;
import org.apache.camel.impl.DefaultCamelContext;
import org.junit.jupiter.api.Test;

// Run in AAS-Camel-DMP's dmp.management module. See freshness-camel.md.
class FreshnessMappingTest {
    private static final String TOPIC = "demo/sample";
    private static final String ORIGINAL = "2026-01-01T12:00:00Z";
    private final Map<String, String> writes = new ConcurrentHashMap<>();
    private final long start = System.nanoTime();

    @Test void baseline() throws Exception {
        run(false, "21.5", ORIGINAL);
    }

    @Test void ignoredExtension() throws Exception {
        run(true, "21.5", ORIGINAL);
    }

    @Test void mixedSampleControl() throws Exception {
        run(false, "22", "2026-01-01T12:00:01Z");
    }

    private void run(boolean extended, String nextReading, String nextTime) throws Exception {
        System.out.printf("CASE extension=%s secondReading=%s%n", extended, nextReading);
        var models = JsonParser.parseString(Files.readString(Path.of("src/test/resources/freshness-example.json")))
                .getAsJsonObject().getAsJsonArray("submodels");
        if (extended) addExtension(models.get(1).getAsJsonObject());

        var recorder = HttpServer.create(new InetSocketAddress("127.0.0.1", 0), 0);
        String prefix = "/submodels/" + AasRepositoryClient.base64UrlIdentifier("https://example.org/data")
                + "/submodel-elements/";
        recorder.createContext(prefix, exchange -> {
            try (exchange) {
                String path = exchange.getRequestURI().getPath();
                if (!exchange.getRequestMethod().equals("PATCH") || !path.endsWith("/$value")) {
                    exchange.sendResponseHeaders(400, -1);
                    return;
                }
                String target = path.substring(prefix.length(), path.length() - "/$value".length());
                String body = new String(exchange.getRequestBody().readAllBytes(), StandardCharsets.UTF_8);
                System.out.printf("PATCH %dms %s %s%n", elapsed(), target, body);
                writes.put(target, JsonParser.parseString(body).getAsString());
                exchange.sendResponseHeaders(204, -1);
            }
        });
        recorder.start();
        try (var repo = new FakeAasRepository(); var broker = new Mqtt5TestBroker();
                var camel = new DefaultCamelContext()) {
            for (var model : models) repo.put(model.toString());
            var base = URI.create("http://127.0.0.1:" + recorder.getAddress().getPort());
            var route = compile(repo, base, extended);
            var inputs = route.sources().stream().map(s -> redirect(s, broker.port())).toList();
            var local = new MappingRoute(route.routeId(), inputs, route.transformation(), route.sinks(), route.response());
            camel.addRoutes(new RouteBuilder() {
                @Override public void configure() { local.build(this); }
            });
            camel.start();
            publish(broker, "21.5", ORIGINAL, "Good");
            writes.clear();
            if (extended) {
                Thread.sleep(5250);
                assertTrue(writes.isEmpty(), writes::toString);
            }
            publish(broker, nextReading, nextTime, "Bad");
        } finally {
            recorder.stop(0);
        }
    }

    private static void addExtension(JsonObject aimc) {
        // MappingConfigurations[0].Sources[0] in the fixed example.
        var reading = aimc.getAsJsonArray("submodelElements").get(0).getAsJsonObject();
        for (int i = 0; i < 3; i++) reading = reading.getAsJsonArray("value").get(0).getAsJsonObject();
        assertEquals("Reading", reading.getAsJsonArray("value").get(1).getAsJsonObject().get("value").getAsString());
        reading.add("extensions", JsonParser.parseString("""
                [{"name":"ExampleMaxSilenceSeconds","valueType":"xs:double","value":"5",
                  "semanticId":{"type":"ExternalReference","keys":[{"type":"GlobalReference",
                  "value":"https://example.org/policy/maxSilenceSeconds"}]}}]
                """));
    }

    private static MappingRoute compile(FakeAasRepository repo, URI base, boolean extended) {
        var sm = repo.client().getSubmodel("https://example.org/aimc");
        assertTrue(sm.found(), sm::detail);
        assertTrue(WireProjection.isAimc(sm.value()));
        var spec = WireProjection.aimc(sm.value());
        if (extended) {
            var extension = spec.mappings().getFirst().sources().getFirst().element().getExtensions().getFirst();
            assertEquals("ExampleMaxSilenceSeconds", extension.getName());
            assertEquals("5", extension.getValue());
        }
        var plan = new MappingPlanCompiler(new AasReferenceResolver(repo.client())).compile(spec);
        assertTrue(plan.found(), plan::detail);
        var result = new ConnectorConfigurationFactory().create(plan.value(), "offline",
                new ConnectorConfigurationFactory.RuntimeSettings(base));
        assertTrue(result.issues().isEmpty(), result.issues()::toString);
        assertEquals(1, result.routes().size());
        var route = assertInstanceOf(MappingRoute.class, result.routes().getFirst());
        assertNull(route.transformation());
        assertEquals(3, route.sources().size());
        assertEquals(3, route.sinks().size());
        return route;
    }

    // Keep the compiled field selection, trigger and MQTT adapter. Only change the broker address.
    private static Source redirect(Source source, int port) {
        var mqtt = assertInstanceOf(MqttSubscription.class, source.endpoint());
        assertEquals("broker.invalid", mqtt.host());
        assertEquals(TOPIC, mqtt.topic());
        assertNull(source.initialRead());
        var local = new MqttSubscription("127.0.0.1", port, mqtt.clientId(), mqtt.topic(), mqtt.credentials(), mqtt.qos());
        return new Source(source.id(), source.sourceId(), local, source.delivery(), source.pollingIntervalMs(),
                source.evaluation(), source.valuePath(), source.schema());
    }

    private long elapsed() {
        return TimeUnit.NANOSECONDS.toMillis(System.nanoTime() - start);
    }

    private void publish(Mqtt5TestBroker broker, String reading, String timestamp, String quality) throws Exception {
        String payload = """
                {"value":%s,"timestamp":"%s","quality":"%s"}""".formatted(reading, timestamp, quality);
        System.out.printf("INPUT %dms %s%n", elapsed(), payload);
        assertTrue(broker.publish(TOPIC, payload) > 0);
        var expected = Map.of("Reading", reading, "MeasuredAt", timestamp, "Quality", quality);
        long deadline = elapsed() + 5000;
        while (!expected.equals(writes) && elapsed() < deadline) Thread.sleep(20);
        // Observe further asynchronous writes without requiring a particular order or count.
        Thread.sleep(350);
        assertEquals(expected, writes);
    }
}
