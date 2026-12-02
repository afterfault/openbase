### CDP gateway

- A client sending a very large CDP message is no longer disconnected when the browser is slow to take it: a missed ping reply while a message is part way through is expected, and the idle timeout still ends a client that stops sending.
