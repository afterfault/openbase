### Compiled functions

- A compiled function run now ends its session before it reports that it ended. Before, a caller that started the next run as soon as one answered could be refused with 429 (project concurrency limit reached) by the session of the run that had just finished.
