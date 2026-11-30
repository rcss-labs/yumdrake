# Two private, encrypted, versioned buckets (and, with workspace_enabled, a third one: see the end of the file).
#   config copies: encrypted with the config-copies key, objects expire after 30 days.
#   log archive:   encrypted with S3-managed keys (the orchestrator writes and
#                  reads it), objects expire after var.log_archive_retention_days.

resource "aws_s3_bucket" "config_copies" {
  bucket = local.config_copies_bucket_name
}

resource "aws_s3_bucket" "log_archive" {
  bucket = local.log_archive_bucket_name
}

locals {
  buckets = {
    config_copies = aws_s3_bucket.config_copies
    log_archive   = aws_s3_bucket.log_archive
  }
}

resource "aws_s3_bucket_public_access_block" "this" {
  for_each = local.buckets

  bucket                  = each.value.id
  block_public_acls       = true
  block_public_policy     = true
  ignore_public_acls      = true
  restrict_public_buckets = true
}

resource "aws_s3_bucket_ownership_controls" "this" {
  for_each = local.buckets

  bucket = each.value.id
  rule {
    object_ownership = "BucketOwnerEnforced"
  }
}

resource "aws_s3_bucket_versioning" "this" {
  for_each = local.buckets

  bucket = each.value.id
  versioning_configuration {
    status = "Enabled"
  }
}

resource "aws_s3_bucket_server_side_encryption_configuration" "config_copies" {
  bucket = aws_s3_bucket.config_copies.id
  rule {
    apply_server_side_encryption_by_default {
      sse_algorithm     = "aws:kms"
      kms_master_key_id = aws_kms_key.config_copies.arn
    }
    bucket_key_enabled = true
  }
}

resource "aws_s3_bucket_server_side_encryption_configuration" "log_archive" {
  bucket = aws_s3_bucket.log_archive.id
  rule {
    apply_server_side_encryption_by_default {
      sse_algorithm = "AES256"
    }
  }
}

# Config copies are deleted 30 days after they are written. Older versions go
# the same way, so a deleted copy does not linger.
resource "aws_s3_bucket_lifecycle_configuration" "config_copies" {
  bucket = aws_s3_bucket.config_copies.id

  rule {
    id     = "expire-after-30-days"
    status = "Enabled"
    filter {}

    expiration {
      days = 30
    }
    noncurrent_version_expiration {
      noncurrent_days = 1
    }
    abort_incomplete_multipart_upload {
      days_after_initiation = 7
    }
  }

  depends_on = [aws_s3_bucket_versioning.this]
}

resource "aws_s3_bucket_lifecycle_configuration" "log_archive" {
  bucket = aws_s3_bucket.log_archive.id

  rule {
    id     = "expire-after-retention"
    status = "Enabled"
    filter {}

    # Same default as YUMDRAKE_LOG_ARCHIVE_RETENTION (365 days = 8760h), which ecs.tf derives from this variable.
    expiration {
      days = var.log_archive_retention_days
    }
    noncurrent_version_expiration {
      noncurrent_days = 30
    }
    abort_incomplete_multipart_upload {
      days_after_initiation = 7
    }
  }

  depends_on = [aws_s3_bucket_versioning.this]
}

data "aws_iam_policy_document" "bucket_tls_only" {
  for_each = local.buckets

  # A Deny for everyone who does not use TLS. The principal is "*" because the
  # statement must cover every caller.
  statement {
    sid       = "DenyInsecureTransport"
    effect    = "Deny"
    actions   = ["s3:*"] # every S3 action: a Deny that must not leave a plain-HTTP path
    resources = [each.value.arn, "${each.value.arn}/*"]
    principals {
      type        = "*"
      identifiers = ["*"]
    }
    condition {
      test     = "Bool"
      variable = "aws:SecureTransport"
      values   = ["false"]
    }
  }
}

resource "aws_s3_bucket_policy" "tls_only" {
  for_each = local.buckets

  bucket = each.value.id
  policy = data.aws_iam_policy_document.bucket_tls_only[each.key].json

  depends_on = [aws_s3_bucket_public_access_block.this]
}

# ---------------------------------------------------------------- workspace

# The workspace: the files a run's steps pass to each other, in one S3 prefix per
# run (runs/<run id>/) and the reused builds of run-code steps (cache/). Yumdrake
# deletes a run's files itself when the run ends; the lifecycle rules are the
# backstop. Not versioned: nothing here is worth keeping, and a delete must be a delete.
resource "aws_s3_bucket" "workspace" {
  count = var.workspace_enabled ? 1 : 0

  bucket = local.workspace_bucket_name
}

resource "aws_s3_bucket_public_access_block" "workspace" {
  count = var.workspace_enabled ? 1 : 0

  bucket                  = aws_s3_bucket.workspace[0].id
  block_public_acls       = true
  block_public_policy     = true
  ignore_public_acls      = true
  restrict_public_buckets = true
}

resource "aws_s3_bucket_ownership_controls" "workspace" {
  count = var.workspace_enabled ? 1 : 0

  bucket = aws_s3_bucket.workspace[0].id
  rule {
    object_ownership = "BucketOwnerEnforced"
  }
}

resource "aws_s3_bucket_server_side_encryption_configuration" "workspace" {
  count = var.workspace_enabled ? 1 : 0

  bucket = aws_s3_bucket.workspace[0].id
  rule {
    apply_server_side_encryption_by_default {
      sse_algorithm = "AES256"
    }
  }
}

resource "aws_s3_bucket_lifecycle_configuration" "workspace" {
  count = var.workspace_enabled ? 1 : 0

  bucket = aws_s3_bucket.workspace[0].id

  rule {
    id     = "expire-run-files"
    status = "Enabled"
    filter {
      prefix = "runs/"
    }
    expiration {
      days = var.workspace_retention_days
    }
    abort_incomplete_multipart_upload {
      days_after_initiation = 1
    }
  }

  rule {
    id     = "expire-cached-builds"
    status = "Enabled"
    filter {
      prefix = "cache/"
    }
    expiration {
      days = var.workspace_cache_retention_days
    }
  }
}

data "aws_iam_policy_document" "workspace_tls_only" {
  count = var.workspace_enabled ? 1 : 0

  # A Deny for everyone who does not use TLS, as for the other buckets.
  statement {
    sid       = "DenyInsecureTransport"
    effect    = "Deny"
    actions   = ["s3:*"] # every S3 action: a Deny that must not leave a plain-HTTP path
    resources = [aws_s3_bucket.workspace[0].arn, "${aws_s3_bucket.workspace[0].arn}/*"]
    principals {
      type        = "*"
      identifiers = ["*"]
    }
    condition {
      test     = "Bool"
      variable = "aws:SecureTransport"
      values   = ["false"]
    }
  }
}

resource "aws_s3_bucket_policy" "workspace" {
  count = var.workspace_enabled ? 1 : 0

  bucket = aws_s3_bucket.workspace[0].id
  policy = data.aws_iam_policy_document.workspace_tls_only[0].json

  depends_on = [aws_s3_bucket_public_access_block.workspace]
}
