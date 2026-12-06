mock_provider "aws" {}

variables {
  account        = "111122223333"
  region         = "us-west-2"
  provision_role = "arn:aws:iam::111122223333:role/provision"
  session        = "jaws-0123456789abcdef0123456789abcdef"
  name           = "results"
  binding        = "0123456789abcdef0123456789abcdef"
  recovery_role  = "arn:aws:iam::444455556666:role/recovery"
  data_role      = "arn:aws:iam::111122223333:role/importer"
  prefix         = "data/"
}

run "reviewed_registry_plan" {
  command = plan
  assert {
    condition     = module.private_bucket.bucket_name == var.name
    error_message = "The registry module must use the physical name reviewed by Core."
  }
}

run "reviewed_reader_plan" {
  command = plan
  variables {
    reader_role = "arn:aws:iam::111122223333:role/reader"
  }
}
