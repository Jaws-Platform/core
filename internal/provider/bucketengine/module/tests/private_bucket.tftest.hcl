mock_provider "aws" {}

variables {
  account        = "111122223333"
  region         = "us-west-2"
  provision_role = "arn:aws:iam::111122223333:role/provision"
  session        = "jaws-00000000000000000000000000000000"
  name           = "results"
  binding        = "00000000000000000000000000000000"
  recovery_role  = "arn:aws:iam::111122223333:role/recovery"
  data_role      = "arn:aws:iam::111122223333:role/importer"
  prefix         = "data/"
}

run "private_bucket_plan" {
  command = plan
  assert {
    condition     = aws_s3_bucket.private.force_destroy == false && aws_s3_bucket.private.tags.JAWSBinding == var.binding
    error_message = "bucket must retain data and identify its reservation"
  }
  assert {
    condition     = aws_s3_bucket_public_access_block.private.block_public_acls && aws_s3_bucket_public_access_block.private.block_public_policy && aws_s3_bucket_public_access_block.private.ignore_public_acls && aws_s3_bucket_public_access_block.private.restrict_public_buckets
    error_message = "all public access blocks must be enabled"
  }
  assert {
    condition     = aws_s3_bucket_versioning.private.versioning_configuration[0].status == "Enabled"
    error_message = "versioning is required"
  }
}

run "prefixed_bucket_preserves_role_and_object_prefix" {
  command = plan
  variables { name = "finance-results" }
  assert {
    condition = (
      aws_s3_bucket.private.bucket == "finance-results" &&
      one([for s in jsondecode(aws_s3_bucket_policy.private.policy).Statement : s.Resource if s.Sid == "Data"]) == "arn:aws:s3:::finance-results/data/*" &&
      one([for s in jsondecode(aws_s3_bucket_policy.private.policy).Statement : s.Principal.AWS if s.Sid == "Data"]) == var.data_role &&
      toset(one([for s in jsondecode(aws_s3_bucket_policy.private.policy).Statement : s.Condition.ArnNotEquals["aws:PrincipalArn"] if s.Sid == "PrivateRoles"])) == toset([var.data_role, var.recovery_role, var.provision_role])
    )
    error_message = "Data access and the principal boundary must use the reviewed bucket, object prefix and original role ARNs."
  }
}

run "account_fallback_grants_recovery_on_exact_bucket" {
  command = plan
  variables {
    name           = "finance-results-333333333333"
    account        = "333333333333"
    provision_role = "arn:aws:iam::333333333333:role/provision"
    data_role      = "arn:aws:iam::333333333333:role/importer"
  }
  assert {
    condition = (
      aws_s3_bucket.private.bucket == var.name &&
      one([for s in jsondecode(aws_s3_bucket_policy.private.policy).Statement : s.Resource if s.Sid == "RecoveryList"]) == "arn:aws:s3:::finance-results-333333333333" &&
      one([for s in jsondecode(aws_s3_bucket_policy.private.policy).Statement : s.Resource if s.Sid == "RecoveryVersions"]) == "arn:aws:s3:::finance-results-333333333333/*" &&
      one([for s in jsondecode(aws_s3_bucket_policy.private.policy).Statement : s.Principal.AWS if s.Sid == "RecoveryVersions"]) == var.recovery_role
    )
    error_message = "The recovery role must receive version access on the reviewed account fallback."
  }
}

run "recorded_legacy_bucket_preserves_recovery" {
  command = plan
  variables { name = "jaws-0123456789abcdef0123456789abcdef0123456789abcdef" }
  assert {
    condition = (
      aws_s3_bucket.private.bucket == var.name &&
      one([for s in jsondecode(aws_s3_bucket_policy.private.policy).Statement : s.Resource if s.Sid == "RecoveryVersions"]) == "arn:aws:s3:::${var.name}/*" &&
      contains(one([for s in jsondecode(aws_s3_bucket_policy.private.policy).Statement : s.Action if s.Sid == "RecoveryVersions"]), "s3:GetObjectVersion") &&
      one([for s in jsondecode(aws_s3_bucket_policy.private.policy).Statement : s.Principal.AWS if s.Sid == "RecoveryVersions"]) == var.recovery_role
    )
    error_message = "The original bucket and recovery principal must retain access to stored versions."
  }
}
