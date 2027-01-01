---
title: "Checksums"
description: "Generate and customize checksum files in GoReleaser so users can verify downloaded release artifacts."
weight: 150
---

GoReleaser generates a `project_1.0.0_checksums.txt` file and uploads it with the
release, so your users can validate if the downloaded files are correct.

By default, this file lists each checksum alongside its artifact name.
Filenames containing backslashes or newlines are escaped the same way GNU
Coreutils does it. With the default SHA-256 algorithm, verify the file with
GNU `sha256sum` from the directory containing the downloaded files:

```sh
sha256sum --check project_1.0.0_checksums.txt
```

On macOS, the built-in `sha256sum` skips escaped entries and still exits
successfully, so install GNU Coreutils and use `gsha256sum` instead.

Use the `checksum` section to customize this file:

```yaml {filename=".goreleaser.yaml"}
checksum:
  # You can change the name of the checksums file.
  #
  # Default: '{{ .ProjectName }}_{{ .Version }}_checksums.txt', or,
  #   when split is set: '{{ .ArtifactName }}.{{ .Algorithm }}'.
  # Templates: allowed.
  name_template: "{{ .ProjectName }}_checksums.txt"

  # Algorithm to be used.
  #
  # Accepted options are:
  # - sha256
  # - sha512
  # - sha1
  # - crc32
  # - md5
  # - sha224
  # - sha384
  # - sha3-256
  # - sha3-512
  # - sha3-224
  # - sha3-384
  # - blake2s
  # - blake2b
  # - blake3
  #
  # Default: 'sha256'.
  algorithm: sha256

  # If true, will create one checksum file for each artifact.
  split: false

  # IDs of artifacts to include in the checksums file.
  #
  # If left empty, all published binaries, archives, linux packages and source archives
  # are included in the checksums file.
  ids:
    - foo
    - bar

  # Disable the generation/upload of the checksum file.
  disable: false

  # You can add extra pre-existing files to the checksums file.
  # The filename on the checksum will be the last part of the path (base).
  # If another file with the same name exists, the last one found will be used.
  #
  # Templates: allowed.
  extra_files:
    - glob: ./path/to/file.txt
    - glob: ./glob/**/to/**/file/**/*
    - glob: ./glob/foo/to/bar/file/foobar/override_from_previous
    - glob: ./single_file.txt
      name_template: file.txt # note that this only works if glob matches 1 file only

  # Additional templated extra files to add to the checksum.
  # Those files will have their contents pass through the template engine,
  # and its results will be added to the checksum.
  #
  # This feature is only available in GoReleaser Pro.
  # Templates: allowed.
  templated_extra_files:
    - src: LICENSE.tpl
      dst: LICENSE.txt
```

## One checksum file per artifact

To generate separate files, set `split: true` and omit `name_template` to use
the default `{{ .ArtifactName }}.{{ .Algorithm }}`.

```yaml {filename=".goreleaser.yaml"}
checksum:
  split: true
```

For example, `app_linux.tar.gz` and `app_windows.zip` get
`app_linux.tar.gz.sha256` and `app_windows.zip.sha256`. Each file contains
only the checksum.

If you customize `name_template`, give each checksum a unique local path
that differs from every artifact path. Each checksum must also have a
unique name among all published release assets.

GoReleaser rejects split checksum paths that already exist. For example,
`{{ .ArtifactName }}` alone would overwrite the archives above. With
`formats: [binary]`, the files can be in different directories but still
have the same name on GitHub Releases. The default
`.{{ .Algorithm }}` suffix avoids both collisions in these examples.

{{< g_templates >}}
