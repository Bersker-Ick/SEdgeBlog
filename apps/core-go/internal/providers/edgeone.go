package providers

import (
	"context"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/build"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/database"
	cos "github.com/tencentyun/cos-go-sdk-v5"
)

var bucketPattern = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{1,62}-[0-9]+$`)
var regionPattern = regexp.MustCompile(`^[a-z]+-[a-z]+(?:-[0-9]+)?$`)

func (c *Client) eoDeploy(ctx context.Context, t Target, artifact *build.Artifact, releaseID string) (Result, error) {
	project, e := c.eoProject(ctx, t)
	if e != nil {
		return Result{}, e
	}
	temp, e := c.eo(ctx, t, "DescribePagesCosTempToken", map[string]any{"ProjectId": text(project, "ProjectId")}, false)
	if e != nil {
		return Result{}, e
	}
	creds := object(temp["Credentials"])
	bucket, region, prefix := text(temp, "Bucket"), text(temp, "Region"), text(temp, "TargetPath")
	if !bucketPattern.MatchString(bucket) || !regionPattern.MatchString(region) || prefix == "" || strings.ContainsAny(prefix, "\\\r\n") || strings.Contains(prefix, "..") || strings.HasPrefix(prefix, "/") || text(creds, "TmpSecretId") == "" || text(creds, "TmpSecretKey") == "" || text(creds, "Token") == "" {
		return Result{}, failure("UPLOAD_CREDENTIALS", "平台未提供有效上传位置", false)
	}
	unique, e := database.NewID()
	if e != nil {
		return Result{}, e
	}
	prefix = strings.TrimSuffix(prefix, "/") + "/sedge-" + releaseID + "-" + unique
	if c.Transfer == nil {
		return Result{}, failure("EXECUTOR_UNAVAILABLE", "上传执行服务尚未配置", false)
	}
	receipt, e := c.Transfer(ctx, TransferPlan{Operation: "edgeone-assets", Directory: artifact.Directory, Files: artifact.Manifest.Files, Bucket: bucket, Region: region, Prefix: prefix}, TransferSecrets{AccessKeyID: text(creds, "TmpSecretId"), SecretAccessKey: text(creds, "TmpSecretKey"), SessionToken: text(creds, "Token")})
	if e != nil {
		return Result{}, e
	}
	if !receipt.Verified {
		return Result{}, failure("UPLOAD_FAILED", "临时文件尚未核验，未提交部署", false)
	}
	if _, e = build.VerifyArtifact(artifact.Directory, releaseID); e != nil {
		return Result{}, e
	}
	if e = c.beforeSubmit(ctx); e != nil {
		return Result{}, e
	}
	env := "Preview"
	if t.Environment == "production" {
		env = "Production"
	}
	response, e := c.eo(ctx, t, "CreatePagesDeployment", map[string]any{"ProjectId": text(project, "ProjectId"), "ViaMeta": "Upload", "Provider": "Upload", "Env": env, "DistType": "Folder", "TempBucketPath": prefix, "BuildFrom": "CLI"}, true)
	if e != nil {
		if uncertain(e) {
			return unknown("", ""), nil
		}
		return Result{}, e
	}
	id := text(response, "DeploymentId")
	if id == "" {
		return unknown("", ""), nil
	}
	return result("verifying", id, ""), nil
}

func (c *Client) transferEO(ctx context.Context, plan TransferPlan, secrets TransferSecrets) error {
	bucket, prefix := plan.Bucket, plan.Prefix
	endpoint, e := url.Parse("https://" + bucket + ".cos.accelerate.myqcloud.com")
	if e != nil {
		return failure("UPLOAD_CREDENTIALS", "平台未提供有效上传位置", false)
	}
	base := c.httpClient()
	transport := base.Transport
	if transport == nil {
		transport = http.DefaultTransport
	}
	base.Transport = &cos.AuthorizationTransport{SecretID: secrets.AccessKeyID, SecretKey: secrets.SecretAccessKey, SessionToken: secrets.SessionToken, Transport: transport}
	sdk := cos.NewClient(&cos.BaseURL{BucketURL: endpoint}, base)
	for _, file := range plan.Files {
		if e = ctx.Err(); e != nil {
			return e
		}
		f, e := os.Open(filepath.Join(plan.Directory, filepath.FromSlash(file.Path)))
		if e != nil {
			return failure("UPLOAD_FAILED", "临时文件读取失败，未提交部署", false)
		}
		taskCtx, cancel := context.WithTimeout(ctx, 45*time.Second)
		response, e := sdk.Object.Put(taskCtx, prefix+"/"+file.Path, io.LimitReader(f, file.Bytes), &cos.ObjectPutOptions{ObjectPutHeaderOptions: &cos.ObjectPutHeaderOptions{ContentLength: file.Bytes}})
		cancel()
		f.Close()
		if response != nil && response.Body != nil {
			response.Body.Close()
		}
		if e != nil {
			return failure("UPLOAD_FAILED", "临时文件上传失败，未提交部署", false)
		}
	}

	return nil
}
