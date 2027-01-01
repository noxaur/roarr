# Development compute

Worktrees share a machine but need independent writable dependencies. npm's download cache still leaves each checkout resolving and installing the same packages. A single snapshot of a clean install amortizes that work and bounds disk use across lockfile changes. Extracting a private copy preserves package symlinks without exposing mutations through hard links. Existing installations still use the local integrity check so deleting a marker forces a clean install.

The last UI bundle is already a bounded compression cache. Indexing its Brotli sidecars by the digest of their decoded bytes survives filename changes and rejects unreadable data. A separate persistent cache would need eviction and would duplicate assets already on disk.

Heavy commands coordinate at the host level because a worker limit inside one test runner cannot see other worktrees. Two file locks allow light contention on larger machines. A single admission queue lets a waiting benchmark drain both slots before later builds enter. Kernel locks go away when processes exit, including after an interruption. Host pressure can include unrelated work, so one build can always proceed, while a benchmark declines to start after sustained contention.
