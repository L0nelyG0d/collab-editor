# Remote state in the bucket created by infra/bootstrap. The bucket name holds
# the account ID, so it is passed at init time instead of being committed:
#   terraform init -backend-config="bucket=collab-editor-tfstate-<account-id>-ap-southeast-2"
terraform {
  backend "s3" {
    key          = "bootstrap/terraform.tfstate"
    region       = "ap-southeast-2"
    profile      = "collab"
    encrypt      = true
    use_lockfile = true
  }
}
