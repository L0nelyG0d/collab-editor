#!/usr/bin/env bash
# Push the Deploy image to ECR, tolerating a lost race on the tag (#290).
# Usage: ecr-push.sh <registry/repository:tag>   (env: AWS_REGION, ECR_REPOSITORY)
#
# Tags are immutable in ECR. If two runs of the same commit both built, the
# second push is refused. When a push fails, ECR is asked again: if the tag
# now exists, another run of this commit pushed it after its own Trivy scan
# passed, and the deploy jobs use that image, so this run carries on. If the
# tag is still missing, or ECR cannot be read, the push error stands and the
# job fails.
set -euo pipefail

image="${1:-}"
tag="${image##*:}"
if [ -z "$image" ] || [ "$tag" = "$image" ] || [ -z "${AWS_REGION:-}" ] || [ -z "${ECR_REPOSITORY:-}" ]; then
	echo "ecr-push: need <registry/repository:tag>, AWS_REGION and ECR_REPOSITORY" >&2
	exit 2
fi

if docker push "$image"; then
	exit 0
fi

echo "ecr-push: push of tag $tag failed; checking whether another run pushed it" >&2
if digest="$(aws ecr describe-images --region "$AWS_REGION" --repository-name "$ECR_REPOSITORY" \
	--image-ids imageTag="$tag" --query 'imageDetails[0].imageDigest' --output text)" &&
	[ -n "$digest" ] && [ "$digest" != None ]; then
	echo "::notice::Tag $tag was pushed by another run of this commit (immutable tag). Deploying that image, $digest; this run's build is discarded."
	exit 0
fi
echo "::error::Push of $image failed and ECR has no image with tag $tag."
exit 1
