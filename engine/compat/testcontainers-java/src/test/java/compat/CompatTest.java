package compat;

import static org.junit.jupiter.api.Assertions.assertEquals;
import static org.junit.jupiter.api.Assertions.assertTrue;

import java.io.BufferedReader;
import java.io.InputStreamReader;
import java.io.OutputStream;
import java.net.Socket;
import java.nio.charset.StandardCharsets;
import org.junit.jupiter.api.Test;
import org.testcontainers.containers.GenericContainer;
import org.testcontainers.containers.Network;
import org.testcontainers.containers.wait.strategy.Wait;
import org.testcontainers.images.builder.Transferable;
import org.testcontainers.utility.DockerImageName;

class CompatTest {
    private static final DockerImageName ALPINE = DockerImageName.parse("alpine:3.22");

    @Test
    void redisPing() throws Exception {
        try (GenericContainer<?> redis = new GenericContainer<>(DockerImageName.parse("redis:7-alpine"))
                .withExposedPorts(6379)
                .waitingFor(Wait.forLogMessage(".*Ready to accept connections.*", 1))) {
            redis.start();
            try (Socket s = new Socket(redis.getHost(), redis.getMappedPort(6379))) {
                s.setSoTimeout(10_000);
                OutputStream out = s.getOutputStream();
                out.write("PING\r\n".getBytes(StandardCharsets.US_ASCII));
                out.flush();
                BufferedReader in = new BufferedReader(new InputStreamReader(s.getInputStream(), StandardCharsets.US_ASCII));
                assertEquals("+PONG", in.readLine());
            }
        }
    }

    @Test
    void execCopyLogs() throws Exception {
        try (GenericContainer<?> c = new GenericContainer<>(ALPINE)
                .withCommand("sh", "-c", "echo started; sleep 300")
                .waitingFor(Wait.forLogMessage(".*started.*", 1))) {
            c.start();
            c.copyFileToContainer(Transferable.of("hello"), "/tmp/f");
            var res = c.execInContainer("cat", "/tmp/f");
            assertEquals(0, res.getExitCode());
            assertEquals("hello", res.getStdout());
            assertTrue(c.getLogs().contains("started"));
        }
    }

    @Test
    void networkAlias() throws Exception {
        try (Network net = Network.newNetwork();
             GenericContainer<?> srv = new GenericContainer<>(ALPINE).withCommand("sleep", "300")
                     .withNetwork(net).withNetworkAliases("srv");
             GenericContainer<?> cli = new GenericContainer<>(ALPINE).withCommand("sleep", "300").withNetwork(net)) {
            srv.start();
            cli.start();
            var res = cli.execInContainer("ping", "-c1", "-W3", "srv");
            assertEquals(0, res.getExitCode(), res.getStderr());
        }
    }
}
