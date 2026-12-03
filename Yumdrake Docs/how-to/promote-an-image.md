# Promote an image and deploy it

Production should run the image that was tested, not a rebuild. The `ecr-promote` step copies the image of the chosen version from the repository where it was built or tested into the service's repository in the run's environment, by digest. The `ecs-deploy` step after it then deploys exactly that image.

## What you need set up

- **The service has an `ecr_repository`** in the environment that receives the image.
- **Both AWS accounts are connected** (the environment's and, when different, the one that holds the image), and each has `enable_ecr_promote` and its repository list set: see [Access for ecr-promote](connect-an-aws-account.md#access-for-ecr-promote).
- **The image is tagged with the version** you will choose in the source repository.
- **The permission to run** the job in the environment.

## The job

```yaml
apiVersion: yumdrake/v1
kind: Job
name: promote-and-deploy
groups:
  backends:
    services: [api]
steps:
  - name: promote
    use: ecr-promote
    group: backends
    from: "apps/{service}"
    from_account: "{build_account}"
    tag: stable
  - name: deploy
    use: ecs-deploy
    group: backends
    needs: [promote]
```

`from_account` and `from_region` are optional (the environment's account and the destination's region). `build_account` is a var of the service in that environment, in quotes. `tag` is an extra tag put on the copied image too; leave it out if you do not need one. It is for a name that moves, such as `stable`, and must not be a version: `{version}` in it is refused, and so is a tag equal to the run's version.

## Plan and review

Plan the run with the version. The plan shows, for each service, the source and destination, the pinned digest (`sha256:...`), the size and whether it will be copied or is already there. The plan fails, and nothing is copied, when:

- the source has no image with that tag;
- the destination already has that version tag on a different image (`a version is never overwritten`): choose another version or fix the tag by hand;
- the service's repository is not in the environment's account (the step writes with that account's credentials);
- the image is larger than the runner's `YUMDRAKE_PROMOTE_MAX_BYTES`;
- a role lacks one of the ECR permissions, named in the failed check.

The deploy of the same service is checked against the promote's source, and uses the pinned digest, so the job plans although the destination does not have the image yet.

## Run it

Start the run. The log of the promote step tells how many layers were copied and how many the destination already had. Running it again after an interruption is harmless: finished layers are skipped, an image already there is accepted, and the version tag is read again right before the image is put. A cancel is seen before the next part of a layer is sent.

**Use immutable tags in the destination repository.** Yumdrake never overwrites the version tag knowingly: it checks it at the plan, before copying and right before the put, and it locks the tag against its own other runs. But ECR has no conditional put, so on a repository with mutable tags another writer could still move the tag between the last read and the put. Only immutable tags make that impossible. The plan has a check, `destination tags`, that says when the repository's tags are mutable.

If the step ends **unknown**, use **Check again**: the step reads the destination, and if the image is there it ends well.

## Things to know

- Restore does not cover `ecr-promote`: nothing is removed. An extra `tag` that moved is not moved back (the log says where it was).
- Signatures, attestations and other referrers are not copied, and layers that live outside the registry are refused.
- A repository with immutable tags refuses an extra tag that would move.
- A layer that is lost mid-upload (an answer that never came for a part or for completing the layer) is copied again from its first byte, and the first range asked from the source is larger than a part and partly unused. Both are only wasteful, not wrong.
- Download links must be https and redirects are refused, so the step does not work against a local AWS emulator that hands out http links.
- A layer with no bytes cannot be copied through the ECR API (ECR cannot complete an upload with no part); the step fails once, up front, naming it. Layers that are non-distributable or live outside the registry are refused.
