package db

import (
	"context"
	"os"
	"reflect"
	"testing"
	"time"

	"github.com/Spiritreader/avior-go/consts"
	"github.com/Spiritreader/avior-go/structs"
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
)

func newJobTestDataStore(t *testing.T) (*DataStore, *structs.Client, *structs.Client) {
	t.Helper()

	uri := os.Getenv("AVOR_TEST_MONGODB_URI")
	if uri == "" {
		t.Skip("set AVOR_TEST_MONGODB_URI to run MongoDB integration tests against an isolated test database")
	}

	client, err := mongo.Connect(options.Client().ApplyURI(uri).SetConnectTimeout(10 * time.Second))
	if err != nil {
		t.Fatalf("connect to test MongoDB: %v", err)
	}

	database := client.Database("avior_go_test_" + bson.NewObjectID().Hex())
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		if err := database.Drop(ctx); err != nil {
			t.Errorf("drop isolated test database: %v", err)
		}
		if err := client.Disconnect(ctx); err != nil {
			t.Errorf("disconnect test MongoDB client: %v", err)
		}
	})

	ds := &DataStore{db: database, client: client}
	client1 := &structs.Client{ID: bson.NewObjectID(), Name: "job-test-client-1"}
	client2 := &structs.Client{ID: bson.NewObjectID(), Name: "job-test-client-2"}
	return ds, client1, client2
}

// Tests job methods
//
// InsertJobForClient: Inserts four jobs, first three to client with highest priority and fourth to client with second highest priority
//
// UpdateJob: Updates first job
//
// GetAllJobs: Retrieves all jobs, four jobs expected
//
// GetJobsForClient: Retrieves all jobs for a given client, three jobs for first and one job for second client expected
//
// DeleteJob: Deletes all jobs, jobs collection should be empty
func TestDataStore_Job(t *testing.T) {
	ds, client1, client2 := newJobTestDataStore(t)

	testJobID1, _ := bson.ObjectIDFromHex("5f49a61f1844fc03f4865692")
	testJobID2, _ := bson.ObjectIDFromHex("5f49ace81844fc1a4027b9c5")
	testJobID3, _ := bson.ObjectIDFromHex("5f49ba031844fc19c0ed54cb")
	testJobID4, _ := bson.ObjectIDFromHex("5f4ab0161844fc0ed8ee9cd9")

	testJob1 := &structs.Job{
		ID:               testJobID1,
		Path:             "\\\\UMS\\wd_usb_8tb\\Recording\\Praxis mit Meerblick - Der Prozess_2020-08-29-01-23-01-Das Erste HD (AC3,deu).ts",
		Name:             "Praxis mit Meerblick - Der Prozess",
		Subtitle:         "Spielfilm Deutschland 2018",
		CustomParameters: nil,
		AssignedClient: structs.DBRef{
			Ref: "clients",
			ID:  "5ae721280b6d431584127c19",
			DB:  "undefined",
		},
		AssignedClientLoaded: nil,
	}
	testJob2 := &structs.Job{
		ID:               testJobID2,
		Path:             "\\\\UMS\\wd_usb_8tb\\Recording\\Uncle (1)_2020-08-29-02-48-00-Einsfestival HD (AC3,deu).ts",
		Name:             "Uncle (1)",
		Subtitle:         "Zurück auf Los",
		CustomParameters: nil,
		AssignedClient: structs.DBRef{
			Ref: "clients",
			ID:  client1.ID,
			DB:  "undefined",
		},
		AssignedClientLoaded: nil,
	}
	testJob3 := &structs.Job{
		ID:               testJobID3,
		Path:             "\\\\UMS\\wd_usb_8tb\\Recording\\Uncle (3)_2020-08-29-03-43-00-Einsfestival HD (AC3,deu).ts",
		Name:             "Uncle (3)",
		Subtitle:         "Letzter Versuch",
		CustomParameters: nil,
		AssignedClient: structs.DBRef{
			Ref: "clients",
			ID:  client1.ID,
			DB:  "undefined",
		},
		AssignedClientLoaded: nil,
	}
	testJob4 := &structs.Job{
		ID:               testJobID4,
		Path:             "\\\\UMS\\wd_usb_8tb\\Recording\\Zu schön für mich_2020-08-29-20-13-02-BR Süd HD (AC3,deu).ts",
		Name:             "Zu schön für mich",
		Subtitle:         "Fernsehfilm Deutschland 2007",
		CustomParameters: nil,
		AssignedClient: structs.DBRef{
			Ref: "clients",
			ID:  client2.ID,
			DB:  "undefined",
		},
		AssignedClientLoaded: nil,
	}

	// Insert job for client
	type args struct {
		job    *structs.Job
		client *structs.Client
	}
	insertJobForClientTests := []struct {
		name    string
		args    args
		wantErr bool
	}{
		{
			name: "InsertJobForClientTest_1",
			args: args{
				job:    testJob1,
				client: client1,
			},
			wantErr: false,
		},
		{
			name: "InsertJobForClientTest_2",
			args: args{
				job:    testJob2,
				client: client1,
			},
			wantErr: false,
		},
		{
			name: "InsertJobForClientTest_3",
			args: args{
				job:    testJob3,
				client: client1,
			},
			wantErr: false,
		},
		{
			name: "InsertJobForClientTest_4",
			args: args{
				job:    testJob4,
				client: client2,
			},
			wantErr: false,
		},
	}
	for _, tt := range insertJobForClientTests {
		t.Run(tt.name, func(t *testing.T) {
			if err := ds.ModifyJob(tt.args.job, tt.args.client.ID, consts.INSERT); (err != nil) != tt.wantErr {
				t.Errorf("DataStore.InsertJobForClient() error = %v, wantErr %v", err, tt.wantErr)
			}
		})
	}

	// Update job
	testJob1.Path = "\\\\UMS\\wd_usb_8tb\\Recording\\Uncle (2)_2020-08-29-03-13-00-Einsfestival HD (AC3,deu).ts"
	testJob1.Name = "Uncle (2)"
	testJob1.Subtitle = "Durch dick und dünn"
	UpdateJobTests := []struct {
		name    string
		job     *structs.Job
		wantErr bool
	}{
		{
			name:    "UpdateJobTest_1",
			job:     testJob1,
			wantErr: false,
		},
	}
	for _, tt := range UpdateJobTests {
		t.Run(tt.name, func(t *testing.T) {
			// ModifyJob rewrites AssignedClient from the clientID passed here, so the
			// update has to name client1 to keep the job assigned to it.
			if err := ds.ModifyJob(tt.job, client1.ID, consts.UPDATE); (err != nil) != tt.wantErr {
				t.Errorf("DataStore.UpdateJob() error = %v, wantErr %v", err, tt.wantErr)
			}
		})
	}

	// Get all jobs
	getAllJobsTests := []struct {
		name    string
		want    []structs.Job
		wantErr bool
	}{
		{
			name:    "GetAllJobsTest_1",
			want:    []structs.Job{*testJob1, *testJob2, *testJob3, *testJob4},
			wantErr: false,
		},
	}
	for _, tt := range getAllJobsTests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := ds.GetAllJobs()
			if (err != nil) != tt.wantErr {
				t.Errorf("DataStore.GetAllJobs() error = %v, wantErr %v", err, tt.wantErr)
				return
			}
			if !reflect.DeepEqual(got, tt.want) {
				t.Errorf("DataStore.GetAllJobs() = %d, want %d", len(got), len(tt.want))
			}
		})
	}

	// Get jobs for client
	testJob1.AssignedClientLoaded = client1
	testJob2.AssignedClientLoaded = client1
	testJob3.AssignedClientLoaded = client1
	testJob4.AssignedClientLoaded = client2
	getJobsForClientTests := []struct {
		name    string
		client  structs.Client
		want    []structs.Job
		wantErr bool
	}{
		{
			name:    "GetJobsForClientTest_1",
			client:  *client1,
			want:    []structs.Job{*testJob1, *testJob2, *testJob3},
			wantErr: false,
		},
		{
			name:    "GetJobsForClientTest_2",
			client:  *client2,
			want:    []structs.Job{*testJob4},
			wantErr: false,
		},
	}
	for _, tt := range getJobsForClientTests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := ds.GetJobsForClient(tt.client)
			if (err != nil) != tt.wantErr {
				t.Errorf("DataStore.GetJobsForClient() error = %v, wantErr %v", err, tt.wantErr)
				return
			}
			if !reflect.DeepEqual(got, tt.want) {
				t.Errorf("DataStore.GetJobsForClient() = %v, want %v", got, tt.want)
			}
		})
	}

	// Get next job for client
	getNextJobForClientTests := []struct {
		name    string
		client  *structs.Client
		want    *structs.Job
		wantErr bool
	}{
		{
			name:    "GetNextJobForClientTest_1",
			client:  client1,
			want:    testJob1,
			wantErr: false,
		},
		{
			name:    "GetNextJobForClientTest_2",
			client:  client2,
			want:    testJob4,
			wantErr: false,
		},
	}
	for _, tt := range getNextJobForClientTests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := ds.GetNextJobForClient(tt.client)
			if (err != nil) != tt.wantErr {
				t.Errorf("DataStore.GetNextJobForClient() error = %v, wantErr %v", err, tt.wantErr)
				return
			}
			if !reflect.DeepEqual(got, tt.want) {
				t.Errorf("DataStore.GetNextJobForClient() = %v, want %v", got, tt.want)
			}
		})
	}

	// Delete job
	deleteJobTests := []struct {
		name    string
		job     *structs.Job
		wantErr bool
	}{
		{
			name:    "DeleteTest_1",
			job:     testJob1,
			wantErr: false,
		},
		{
			name:    "DeleteTest_2",
			job:     testJob2,
			wantErr: false,
		},
		{
			name:    "DeleteTest_3",
			job:     testJob3,
			wantErr: false,
		},
		{
			name:    "DeleteTest_4",
			job:     testJob4,
			wantErr: false,
		},
	}
	for _, tt := range deleteJobTests {
		t.Run(tt.name, func(t *testing.T) {
			if err := ds.ModifyJob(tt.job, bson.NilObjectID, consts.DELETE); (err != nil) != tt.wantErr {
				t.Errorf("DataStore.DeleteJob() error = %v, wantErr %v", err, tt.wantErr)
			}
		})
	}
}
