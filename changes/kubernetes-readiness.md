### Kubernetes

- The control plane stays reachable while many sessions start at once. Its
  readiness check waited behind session work for the Kubernetes API, and three
  late answers made Kubernetes stop sending it traffic.
- Sessions that start together no longer wait on each other for the Kubernetes
  API: the client is allowed 50 requests a second, up from 5.
