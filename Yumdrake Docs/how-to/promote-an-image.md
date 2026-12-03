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

`from_account` and `from_region` are optional (the environment's account and the destination's region). `build_account` is a var of the service in that environment, in quotes. `tag` is an extra tag, such as `stable`, put on the copied image too; leave it out if you do not need one.

## Plan and review

Plan the run with the version. The plan shows, for each service, the source and destination, the pinned digest (`sha256:...`), the size and whether it will be copied or is already there. The plan fails, and nothing is copied, when:

- the source has no image with that tag;
- the destination already has that version tag on a different image (`a version is never overwritten`): choose another version or fix the tag by hand;
- the image is larger than the runner's `YUMDRAKE_PROMOTE_MAX_BYTES`;
- a role lacks one of the ECR permissions, named in the failed check.

The deploy of the same service is checked against the promote's source, and uses the pinned digest, so the job plans although the destination does not have the image yet.

## Run it

Start the run. The log of the promote step tells how many layers were copied and how many the destination already had. Running it again after an interruption is harmless: finished layers are skipped, an image already there is accepted, and the version tag is read again right before the image is put, so it can never be overwritten.

If the step ends **unknown**, use **Check again**: the step reads the destination, and if the image is there it ends well.

## Things to know

- Restore does not cover `ecr-promote`: nothing is removed. An extra `tag` that moved is not moved back (the log says where it was).
- Signatures, attestations and other referrers are not copied, and layers that live outside the registry are refused.
- A repository with immutable tags refuses an extra tag that would move.
