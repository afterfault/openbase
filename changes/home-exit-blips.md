### Home exit

- A home exit no longer drops after one late ping: both sides allow three in a row, which a laptop under memory pressure hit every few minutes. A page load that starts while a recently connected exit is reconnecting waits up to 10 seconds for it instead of failing with `ERR_TUNNEL_CONNECTION_FAILED`.
