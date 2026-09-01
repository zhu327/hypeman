Firecracker binaries are downloaded at build/test time.

Run:

  make download-firecracker-binaries

Binaries are not committed to git on the upstream branch. On the firepaas-lib branch, x86_64 release binaries are committed so the module can be consumed remotely (go:embed requires the files at compile time); aarch64 files are placeholders and can be populated with `make download-firecracker-binaries`.
