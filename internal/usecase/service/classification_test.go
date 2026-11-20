package service_test

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	storage "pkb/internal/adapters/db"
	"pkb/internal/usecase/domain"
	"pkb/internal/usecase/service"
	"pkb/mocks"

	"github.com/jmoiron/sqlx"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
)

const emptyClassification = `{"Result":[]}`

type classifierFixture struct {
	classifier *service.Classifier
	repo       *storage.Repository
	model      *mocks.MockModelClient
}

func newClassifierFixture(t *testing.T) *classifierFixture {
	t.Helper()
	database, err := sqlx.Connect("sqlite3", ":memory:")
	require.NoError(t, err)
	database.SetMaxOpenConns(1)
	t.Cleanup(func() {
		require.NoError(t, database.Close())
	})
	require.NoError(t, storage.Migrate(t.Context(), database))

	repo := storage.NewRepository(database)
	model := mocks.NewMockModelClient(t)
	return &classifierFixture{
		classifier: service.NewClassifier(repo, storage.NewTransactor(database), model),
		repo:       repo,
		model:      model,
	}
}

func (fixture *classifierFixture) startWorker(t *testing.T) {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		fixture.classifier.ProcessJobWorker(ctx)
	}()
	t.Cleanup(func() {
		cancel()
		<-stopped
	})
}

func (fixture *classifierFixture) saveJob(t *testing.T, status domain.JobStatus, attempts int) domain.Job {
	t.Helper()
	message := &domain.SourceMessage{SourceType: domain.SourceTypeWebUI, RawText: "original message"}
	messageID, err := fixture.repo.SaveMessage(t.Context(), message)
	require.NoError(t, err)
	message.ID = messageID
	job := domain.Job{
		JobType:       domain.JobTypeClassifyMessage,
		Status:        status,
		Attempts:      attempts,
		SourceMessage: message,
	}
	if status == domain.JobStatusFailed {
		job.Error = new("previous classification failure")
	}
	require.NoError(t, fixture.repo.SaveJob(t.Context(), &job))
	return job
}

func (fixture *classifierFixture) requireDone(t *testing.T, id int64, attempts int) {
	t.Helper()
	require.EventuallyWithT(t, func(check *assert.CollectT) {
		job, err := fixture.repo.GetJobByID(t.Context(), id)
		if assert.NoError(check, err) {
			assert.Equal(check, domain.JobStatusDone, job.Status)
			assert.Equal(check, attempts, job.Attempts)
			assert.Nil(check, job.Error)
		}
	}, 5*time.Second, 10*time.Millisecond, "job %d did not complete", id)
}

func TestRecoverJobsWhileWorkerIsRunning(t *testing.T) {
	fixture := newClassifierFixture(t)
	active := fixture.saveJob(t, domain.JobStatusPending, 0)
	started, resume := make(chan struct{}), make(chan struct{})
	fixture.model.EXPECT().GenerateJSON(mock.Anything, mock.Anything).
		RunAndReturn(func(ctx context.Context, _ service.GenerateRequest) (json.RawMessage, error) {
			close(started)
			select {
			case <-resume:
				return json.RawMessage(emptyClassification), nil
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		}).Once()
	fixture.model.EXPECT().GenerateJSON(mock.Anything, mock.Anything).
		Return(json.RawMessage(emptyClassification), nil).Once()
	require.NoError(t, fixture.classifier.RecoverPendingJobs(t.Context()))
	fixture.startWorker(t)
	select {
	case <-started:
	case <-time.After(5 * time.Second):
		t.Fatal("worker did not start the pending job")
	}

	interrupted := fixture.saveJob(t, domain.JobStatusRunning, 1)
	require.NoError(t, fixture.classifier.RecoverPendingJobs(t.Context()))
	storedActive, err := fixture.repo.GetJobByID(t.Context(), active.ID)
	require.NoError(t, err)
	require.Equal(t, domain.JobStatusRunning, storedActive.Status)
	storedInterrupted, err := fixture.repo.GetJobByID(t.Context(), interrupted.ID)
	require.NoError(t, err)
	require.Equal(t, domain.JobStatusPending, storedInterrupted.Status)

	close(resume)
	fixture.requireDone(t, active.ID, 1)
	fixture.requireDone(t, interrupted.ID, 2)
}

func TestFailedJobsRequireManualRetry(t *testing.T) {
	fixture := newClassifierFixture(t)
	const attempts = 100
	failed := fixture.saveJob(t, domain.JobStatusFailed, attempts)
	fixture.model.EXPECT().GenerateJSON(mock.Anything, mock.Anything).
		Return(json.RawMessage(emptyClassification), nil).Once()
	fixture.startWorker(t)
	require.NoError(t, fixture.classifier.RecoverPendingJobs(t.Context()))
	stored, err := fixture.repo.GetJobByID(t.Context(), failed.ID)
	require.NoError(t, err)
	require.Equal(t, domain.JobStatusFailed, stored.Status)
	require.Equal(t, attempts, stored.Attempts)
	require.Equal(t, failed.Error, stored.Error)

	require.NoError(t, fixture.classifier.RetryFailedJob(t.Context(), failed.ID))
	fixture.requireDone(t, failed.ID, attempts+1)
}
