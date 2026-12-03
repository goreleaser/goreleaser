---
title: "CircleCI"
description: "Configure a CircleCI workflow to build and publish releases with GoReleaser on Git tags."
weight: 30
---

Here is how to do it with [CircleCI](https://circleci.com):

```yaml {filename=".circleci/config.yml"}
version: 2.1
workflows:
  main:
    jobs:
      - release:
          # Only run this job on git tag pushes
          filters:
            branches:
              ignore: /.*/
            tags:
              only: /v[0-9]+(\.[0-9]+)*(-.*)*/
jobs:
  release:
    docker:
      - image: cimg/go:1.20
    steps:
      - checkout
      - run: curl -sfL https://goreleaser.com/static/run | bash
```
