### Saved contexts

- An extension used with a saved context keeps its background service worker.
  Every second session had none, because the context was saved without the
  worker's script. Service workers that sites registered are fixed too. A
  context saved by an earlier version can miss the worker in one more session
  ([#236](https://github.com/afterfault/openbase/issues/236)).
