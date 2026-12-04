mock_provider "aws" {}

variables {
  account        = "111122223333"
  region         = "us-west-2"
  provision_role = "arn:aws:iam::111122223333:role/provision"
  session        = "jaws-00000000000000000000000000000000"
  name           = "jaws-generic-fixture"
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
