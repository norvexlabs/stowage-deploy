# Changelog

Releases of stowage-deploy. The top entry is the version the build carries; it is dated when it is
released (a pushed `v*` tag publishes it).

## [0.1.0]

- First release: stacks of Stowage releases on Scaleway and TrueNAS SCALE, each unit a product's
  OpenTofu root module from its signed release in the registry, pinned by digest: `create`, `add`,
  `remove`, `reconfigure`, `credentials`, `release`, `upgrade`, `stop`, `start`, `check`,
  `backup`, `restore`, `adopt`, `list`, `show`, `logs`, `tf`, `templates`, `bootstrap`, `version`.
  States and records in the cloud's bucket or in a directory of the operator's machine. Not yet
  proven on a cloud.
