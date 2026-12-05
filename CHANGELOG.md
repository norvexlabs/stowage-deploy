# Changelog

Releases of stowage-deploy. The top entry is the version the build carries; it is dated when it is
released (a pushed `v*` tag publishes it).

## [0.1.0]

- First release: stacks of Stowage releases on Scaleway and TrueNAS SCALE, each unit a product's
  OpenTofu root module from its signed release in the registry, pinned by digest: `create`, `add`,
  `remove`, `reconfigure`, `credentials`, `release`, `upgrade`, `stop`, `start`, `check`,
  `backup`, `backup import`, `restore`, `adopt`, `list`, `show`, `logs`, `tf`, `templates`, `bootstrap`, `version`.
  A deployment is made from a backup set (`create --from-set`), one taken before it was removed
  or one imported from another operator's archives and exports. A create option is taken by a
  unit whose root declares its variable or whose handoffs answer with it.
  States and records in the cloud's bucket or in a directory of the operator's machine. The
  operators' age keys (`AGE_RECIPIENTS`, 1 to 15) are post-quantum (`age1pq1…`) or classic,
  never both; the backup identity is made of their kind and keeps it, so keys of the other kind
  are refused for that store. Not yet proven on a cloud.
