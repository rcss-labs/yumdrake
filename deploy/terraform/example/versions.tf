terraform {
  required_version = ">= 1.17.2, < 2.0.0"

  required_providers {
    aws = {
      source  = "hashicorp/aws"
      version = "~> 6.74.0"
    }
    # Generates the service passwords (see secrets.tf).
    random = {
      source  = "hashicorp/random"
      version = "~> 3.8"
    }
  }
}
